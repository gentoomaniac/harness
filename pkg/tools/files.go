package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/model"
)

// MaxExcerptLines is the most lines one read_excerpt call may ask for (R5).
const MaxExcerptLines = 200

// defaultExcerptLines is how many lines read_excerpt returns when the model gives no count.
const defaultExcerptLines = 40

// noticeBytes is the room read_excerpt keeps for its closing line ("[cut at ...; read on with
// start=N]").
const noticeBytes = 80

// maxLineBytes is the longest line read_excerpt reads; a file with a longer one is refused.
const maxLineBytes = 1 << 20

// ReadExcerpt is the tool that shows part of a file the step names.
func (f Files) ReadExcerpt() Tool {
	return Tool{
		Def: model.ToolDef{
			Name:        "read_excerpt",
			Description: fmt.Sprintf("Read lines of one of the step's files. At most %d lines are asked for, but the answer is cut to %d lines and %d bytes; ask again with a later start to read on.", MaxExcerptLines, f.MaxLines, f.MaxBytes),
			Parameters: schema(map[string]any{
				"file":  map[string]any{"type": "string", "description": "path of the file, as the step names it"},
				"start": map[string]any{"type": "integer", "description": "first line, counting from 1"},
				"lines": map[string]any{"type": "integer", "description": fmt.Sprintf("how many lines, 1 to %d", MaxExcerptLines)},
			}, "file"),
		},
		Run: f.readExcerpt,
	}
}

func (f Files) readExcerpt(_ context.Context, arguments json.RawMessage) (string, error) {
	var args struct {
		File  *string `json:"file"`
		Start *int    `json:"start"`
		Lines *int    `json:"lines"`
	}
	if err := json.Unmarshal(arguments, &args); err != nil {
		return "", fmt.Errorf("the arguments are not valid: %w", err)
	}
	if args.File == nil {
		return "", errors.New("file is required: the path of the file, as the step names it")
	}
	start, lines := 1, defaultExcerptLines
	if args.Start != nil {
		start = *args.Start
	}
	if args.Lines != nil {
		lines = *args.Lines
	}
	if start < 1 || lines < 1 {
		return "", errors.New("start and lines must be 1 or more")
	}
	lines = min(lines, MaxExcerptLines)

	rel, err := f.resolveNamed(*args.File)
	if err != nil {
		return "", err
	}
	file, err := f.openRead(rel)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return f.excerpt(file, start, lines)
}

// excerpt returns the wanted lines from start, cut to the tool's own line and byte limits, with
// a closing line that tells where to read on. The cut keeps the beginning, unlike capout: for
// a file the next part is wanted, not the end.
func (f Files) excerpt(file io.Reader, start, wanted int) (string, error) {
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, maxLineBytes)
	var lines []string
	more := false
	for number := 1; scanner.Scan(); number++ {
		if number < start {
			continue
		}
		if len(lines) == wanted {
			more = true
			break
		}
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read the file: %w", err)
	}
	if len(lines) == 0 {
		return fmt.Sprintf("[the file has no line %d]\n", start), nil
	}

	var out strings.Builder
	shown := 0
	// Room for the closing notice is kept free, so the whole answer stays inside the limits.
	budget := max(f.MaxBytes-noticeBytes, 1)
	for shown < len(lines) && shown < f.MaxLines-1 && out.Len()+len(lines[shown])+1 <= budget {
		out.WriteString(lines[shown] + "\n")
		shown++
	}
	if shown == 0 { // a first line that alone is over the limit
		out.WriteString(capout.TruncateBytes(lines[0], budget-1) + "\n")
		shown = 1
	}
	switch {
	case shown < len(lines):
		fmt.Fprintf(&out, "[cut at the output limit; read on with start=%d]\n", start+shown)
	case more:
		fmt.Fprintf(&out, "[more lines follow; read on with start=%d]\n", start+shown)
	}
	return out.String(), nil
}

// Edit is the tool that replaces text in a file the step names (edit_from_words only).
func (f Files) Edit() Tool {
	return Tool{
		Def: model.ToolDef{
			Name:        "edit",
			Description: "Replace text in one of the step's files. The old text must occur exactly once; make it long enough to be unique.",
			Parameters: schema(map[string]any{
				"file": map[string]any{"type": "string", "description": "path of the file, as the step names it"},
				"old":  map[string]any{"type": "string", "description": "the exact text to replace, once in the file"},
				"new":  map[string]any{"type": "string", "description": "the text that takes its place"},
			}, "file", "old", "new"),
		},
		Run: f.edit,
	}
}

func (f Files) edit(ctx context.Context, arguments json.RawMessage) (string, error) {
	var args struct {
		File *string `json:"file"`
		Old  *string `json:"old"`
		New  *string `json:"new"`
	}
	if err := json.Unmarshal(arguments, &args); err != nil {
		return "", fmt.Errorf("the arguments are not valid: %w", err)
	}
	if args.File == nil || args.Old == nil || args.New == nil {
		return "", errors.New("file, old and new are all required, and must be strings")
	}
	switch {
	case *args.Old == "":
		return "", errors.New("old must not be empty")
	case *args.Old == *args.New:
		return "", errors.New("old and new are the same, so nothing would change")
	}
	rel, err := f.resolveNamed(*args.File)
	if err != nil {
		return "", err
	}
	if err := f.Guard.CheckUntrustedEdit(rel); err != nil {
		return "", err
	}
	if err := replaceOnceAt(ctx, f.Guard, rel, f.MaxFileBytes, *args.Old, *args.New); err != nil {
		var notSynced *syncError
		if !errors.As(err, &notSynced) {
			return "", err
		}
		// The edit is made; telling the model it failed would make it apply it twice.
		return "edited " + *args.File + " (warning: " + err.Error() + ")", nil
	}
	return "edited " + *args.File, nil
}
