package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/pathguard"
)

// workspace is a temp workspace with a deny folder and a folder outside of it.
type workspace struct {
	t       *testing.T
	root    string
	outside string
	files   Files
}

func newWorkspace(t *testing.T, named ...string) *workspace {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "secret"), 0o755); err != nil {
		t.Fatal(err)
	}
	guard, err := pathguard.New(root, []string{"secret"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { guard.Close() })
	return &workspace{t: t, root: root, outside: outside, files: NewFiles(guard, root, named, 40, 4096, 1<<20)}
}

func (w *workspace) write(name, content string) string {
	w.t.Helper()
	path := filepath.Join(w.root, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
	return path
}

func (w *workspace) link(name, target string) {
	w.t.Helper()
	if err := os.Symlink(target, filepath.Join(w.root, name)); err != nil {
		w.t.Fatal(err)
	}
}

func call(t *testing.T, tool Tool, arguments string) (string, error) {
	t.Helper()
	return tool.Run(context.Background(), json.RawMessage(arguments))
}

func numbered(count int) string {
	var lines []string
	for i := 1; i <= count; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestReadExcerptReturnsTheRequestedLines(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.write("a.txt", numbered(10))
	got, err := call(t, ws.files.ReadExcerpt(), `{"file":"a.txt","start":3,"lines":2}`)
	if err != nil {
		t.Fatal(err)
	}
	if want := "line 3\nline 4\n[more lines follow; read on with start=5]\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadExcerptDefaultsToTheStart(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.write("a.txt", "one\ntwo\n")
	got, err := call(t, ws.files.ReadExcerpt(), `{"file":"a.txt"}`)
	if err != nil || got != "one\ntwo\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestReadExcerptIsCappedLikeCommandOutput(t *testing.T) {
	ws := newWorkspace(t, "big.txt")
	ws.write("big.txt", numbered(500))
	got, err := call(t, ws.files.ReadExcerpt(), `{"file":"big.txt","lines":9999}`)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != 40 || lines[0] != "line 1" || lines[38] != "line 39" || !strings.Contains(lines[39], "start=40") {
		t.Errorf("got %d lines, first %q, last %q", len(lines), lines[0], lines[len(lines)-1])
	}
}

func TestReadExcerptByteLimit(t *testing.T) {
	ws := newWorkspace(t, "wide.txt")
	ws.write("wide.txt", strings.Repeat(strings.Repeat("x", 99)+"\n", 100))
	got, err := call(t, ws.files.ReadExcerpt(), `{"file":"wide.txt","lines":100}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 4096 || !strings.Contains(got, "[cut at the output limit; read on with start=") {
		t.Errorf("%d bytes, tail %q", len(got), got[len(got)-70:])
	}
}

func TestReadExcerptCutsOneHugeLine(t *testing.T) {
	ws := newWorkspace(t, "one.txt")
	ws.write("one.txt", strings.Repeat("é", 5000)+"\nnext\n")
	got, err := call(t, ws.files.ReadExcerpt(), `{"file":"one.txt"}`)
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(got, "\n")
	if len(first) > 4096 || len(first)%2 != 0 || !strings.Contains(got, "read on with start=2") {
		t.Errorf("first line is %d bytes: %q", len(first), got[len(got)-60:])
	}
}

func TestReadExcerptPastTheEnd(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.write("a.txt", "one\n")
	got, err := call(t, ws.files.ReadExcerpt(), `{"file":"a.txt","start":9}`)
	if err != nil || !strings.Contains(got, "no line 9") {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestFileToolsRefuse(t *testing.T) {
	ws := newWorkspace(t, "named.txt", "secret/key.txt", "../outside.txt", "alias.txt", "escape.txt", "dirlink/inner.txt")
	if err := os.Mkdir(filepath.Join(ws.root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws.write("sub/inner.txt", "ok\n")
	ws.write("named.txt", "ok\n")
	ws.write("other.txt", "not named\n")
	ws.write("secret/key.txt", "key\n")
	if err := os.WriteFile(filepath.Join(ws.outside, "outside.txt"), []byte("out\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws.link("alias.txt", "named.txt")
	ws.link("dirlink", "sub")
	ws.link("escape.txt", filepath.Join(ws.outside, "outside.txt"))

	tests := []struct {
		name string
		file string
		want string
	}{
		{"a file the step does not name", "other.txt", "not one of the files this step names"},
		{"a named file in the deny list", "secret/key.txt", "denied"},
		{"a named file outside the workspace", "../outside.txt", "outside the workspace"},
		{"a symlink to another named file", "alias.txt", "symlink"},
		{"a file behind a symlinked folder", "dirlink/inner.txt", "symlink"},
		{"a symlink out of the workspace", "escape.txt", "outside the workspace"},
		{"a path that reaches a named file by a detour", "secret/../other.txt", "not one of the files"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			arguments := fmt.Sprintf(`{"file":%q,"old":"ok","new":"x"}`, tt.file)
			for name, tool := range map[string]Tool{"read_excerpt": ws.files.ReadExcerpt(), "edit": ws.files.Edit()} {
				if _, err := call(t, tool, arguments); err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("%s: error = %v, want it to contain %q", name, err, tt.want)
				}
			}
		})
	}
	if got, _ := os.ReadFile(filepath.Join(ws.outside, "outside.txt")); string(got) != "out\n" {
		t.Errorf("a file outside the workspace changed: %q", got)
	}
}

func TestReadExcerptArgumentErrors(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.write("a.txt", "one\n")
	for _, arguments := range []string{
		`{"file":"a.txt","start":-1}`, `{"file":"a.txt","lines":-2}`, `{"file":3}`, `not json`,
		`{}`, `{"file":null}`, `{"file":"a.txt","start":"2"}`, `{"file":"a.txt","lines":1.5}`,
	} {
		if _, err := call(t, ws.files.ReadExcerpt(), arguments); err == nil {
			t.Errorf("%s was accepted", arguments)
		}
	}
}

func TestReadExcerptIgnoresUnknownArguments(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.write("a.txt", "one\n")
	if got, err := call(t, ws.files.ReadExcerpt(), `{"file":"a.txt","start":null,"why":"to read"}`); err != nil || got != "one\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestReadExcerptSurvivesAnyBudget(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.write("a.txt", "one\ntwo\n")
	for _, limits := range [][2]int{{1, 1}, {0, 0}, {5, 10}, {1, 500}} {
		ws.files.MaxLines, ws.files.MaxBytes = limits[0], limits[1]
		if _, err := call(t, ws.files.ReadExcerpt(), `{"file":"a.txt"}`); err != nil {
			t.Errorf("limits %v: %v", limits, err)
		}
	}
}

func TestToolsDoNotFollowALinkSwappedInAfterTheChecks(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.write("a.txt", "ok\n")
	secret := filepath.Join(ws.outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(ws.root, "a.txt")); err != nil {
		t.Fatal(err)
	}
	ws.link("a.txt", secret)

	// The checks of resolveNamed are skipped: the kernel must refuse the link by itself.
	if file, err := ws.files.openRead("a.txt"); err == nil {
		file.Close()
		t.Error("openRead followed a symlink")
	}
	if err := replaceOnceAt(context.Background(), ws.files.Guard, "a.txt", 0, "ok", "changed"); err == nil {
		t.Error("replaceOnceAt followed a symlink")
	}
	if got, _ := os.ReadFile(secret); string(got) != "ok\n" {
		t.Errorf("a file outside the workspace changed: %q", got)
	}
}

func TestEditIsDroppedWhenTheFileChangedUnderneath(t *testing.T) {
	ws := newWorkspace(t, "f.txt")
	path := ws.write("f.txt", "one\ntwo\n")
	beforeRecheck = func() {
		if err := os.WriteFile(path, []byte("one\nTWO\n"), 0o644); err != nil {
			t.Error(err)
		}
	}
	defer func() { beforeRecheck = func() {} }()

	_, err := call(t, ws.files.Edit(), `{"file":"f.txt","old":"one","new":"1"}`)
	if err == nil || !strings.Contains(err.Error(), "changed while it was edited") {
		t.Errorf("error = %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "one\nTWO\n" {
		t.Errorf("content = %q", got)
	}
	entries, _ := os.ReadDir(ws.root)
	if len(entries) != 2 { // f.txt and secret/: the temp file is removed
		t.Errorf("leftovers: %v", entries)
	}
}

func TestEditReplacesExactlyOnceAndKeepsTheMode(t *testing.T) {
	ws := newWorkspace(t, "run.sh")
	path := ws.write("run.sh", "echo one\necho two\n")
	if err := os.Chmod(path, 0o750); err != nil {
		t.Fatal(err)
	}
	got, err := call(t, ws.files.Edit(), `{"file":"run.sh","old":"echo two","new":"echo 2"}`)
	if err != nil || got != "edited run.sh" {
		t.Fatalf("got %q, %v", got, err)
	}
	content, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	if string(content) != "echo one\necho 2\n" || info.Mode().Perm() != 0o750 {
		t.Errorf("content %q, mode %v", content, info.Mode().Perm())
	}
	entries, _ := os.ReadDir(ws.root)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || strings.HasSuffix(entry.Name(), ".tmp") {
			t.Errorf("leftover temp file %s", entry.Name())
		}
	}
}

func TestEditNeedsTheOldTextExactlyOnce(t *testing.T) {
	ws := newWorkspace(t, "f.txt")
	path := ws.write("f.txt", "a b a\n")
	tests := []struct{ arguments, want string }{
		{`{"file":"f.txt","old":"a","new":"x"}`, "occurs 2 times"},
		{`{"file":"f.txt","old":"zzz","new":"x"}`, "occurs 0 times"},
		{`{"file":"f.txt","old":"","new":"x"}`, "old must not be empty"},
		{`{"file":"f.txt","old":1}`, "not valid"},
		{`{"file":"f.txt","old":"a"}`, "all required"},
		{`{"file":"f.txt","old":"a","new":null}`, "all required"},
		{`{"old":"a","new":"b"}`, "all required"},
		{`{"file":"f.txt","old":"a b","new":"a b"}`, "nothing would change"},
	}
	for _, tt := range tests {
		if _, err := call(t, ws.files.Edit(), tt.arguments); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error = %v, want %q", tt.arguments, err, tt.want)
		}
	}
	if content, _ := os.ReadFile(path); string(content) != "a b a\n" {
		t.Errorf("file changed: %q", content)
	}
}

func TestParseFinish(t *testing.T) {
	long := strings.Repeat("é", MaxNotesRunes+1)
	tests := []struct {
		name      string
		arguments string
		fixIDs    []string
		want      Finish
		wantErr   string
	}{
		{"retry", `{"step_id":"s","decision":"retry","result_line":"flaky"}`, nil, Finish{StepID: "s", Decision: "retry", ResultLine: "flaky"}, ""},
		{"fix", `{"step_id":"s","decision":"fix","result_line":"r","fix_id":"f1","notes":"n"}`, []string{"f1"}, Finish{StepID: "s", Decision: "fix", ResultLine: "r", FixID: "f1", Notes: "n"}, ""},
		{"fix_id of a non-fix decision is dropped", `{"step_id":"s","decision":"retry","result_line":"r","fix_id":"f1"}`, []string{"f1"}, Finish{StepID: "s", Decision: "retry", ResultLine: "r"}, ""},
		{"notes at the limit", `{"step_id":"s","decision":"retry","result_line":"r","notes":"` + strings.Repeat("é", MaxNotesRunes) + `"}`, nil, Finish{StepID: "s", Decision: "retry", ResultLine: "r", Notes: strings.Repeat("é", MaxNotesRunes)}, ""},
		{"wrong step", `{"step_id":"x","decision":"retry","result_line":"r"}`, nil, Finish{}, `step_id must be "s"`},
		{"unknown decision", `{"step_id":"s","decision":"maybe","result_line":"r"}`, nil, Finish{}, "decision must be one of"},
		{"missing result_line", `{"step_id":"s","decision":"retry"}`, nil, Finish{}, "result_line is required"},
		{"notes too long", `{"step_id":"s","decision":"retry","result_line":"r","notes":"` + long + `"}`, nil, Finish{}, "at most 300"},
		{"fix without known fixes", `{"step_id":"s","decision":"fix","result_line":"r","fix_id":"f1"}`, nil, Finish{}, "no known fixes"},
		{"fix with an unknown id", `{"step_id":"s","decision":"fix","result_line":"r","fix_id":"nope"}`, []string{"f1", "f2"}, Finish{}, "one of f1, f2"},
		{"unknown field is ignored", `{"step_id":"s","decision":"retry","result_line":"r","extra":1}`, nil, Finish{StepID: "s", Decision: "retry", ResultLine: "r"}, ""},
		{"a decision the role does not offer", `{"step_id":"s","decision":"done","result_line":"r"}`, nil, Finish{}, "decision must be one of retry, fix, escalate"},
		{"result_line over the limit", `{"step_id":"s","decision":"retry","result_line":"` + strings.Repeat("é", MaxResultLineRunes+1) + `"}`, nil, Finish{}, "at most 200"},
		{"result_line at the limit", `{"step_id":"s","decision":"retry","result_line":"` + strings.Repeat("é", MaxResultLineRunes) + `"}`, nil, Finish{StepID: "s", Decision: "retry", ResultLine: strings.Repeat("é", MaxResultLineRunes)}, ""},
		{"result_line with a line break", `{"step_id":"s","decision":"retry","result_line":"a\nb"}`, nil, Finish{}, "one line"},
		{"result_line with an escape", `{"step_id":"s","decision":"retry","result_line":"a\u001b[2Jb"}`, nil, Finish{}, "one line"},
		{"notes with line breaks", `{"step_id":"s","decision":"retry","result_line":"r","notes":"a\nb"}`, nil, Finish{StepID: "s", Decision: "retry", ResultLine: "r", Notes: "a\nb"}, ""},
		{"notes with an escape", `{"step_id":"s","decision":"retry","result_line":"r","notes":"a\u001bb"}`, nil, Finish{}, "control characters"},
		{"notes with a carriage return", `{"step_id":"s","decision":"retry","result_line":"r","notes":"a\rb"}`, nil, Finish{}, "control characters"},
		{"a wrong type", `{"step_id":"s","decision":"retry","result_line":5}`, nil, Finish{}, "not valid"},
		{"not an object", `"retry"`, nil, Finish{}, "not valid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseFinish(json.RawMessage(tt.arguments), "s", []string{"retry", "fix", "escalate"}, tt.fixIDs)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("got %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

func TestFinishStepDefOffersTheKnownFixes(t *testing.T) {
	with := FinishStepDef("s", []string{"retry", "fix", "escalate"}, []string{"f1"})
	if !strings.Contains(string(with.Parameters), `"enum":["f1"]`) || !strings.Contains(string(with.Parameters), `"enum":["retry","fix","escalate"]`) || !strings.Contains(with.Description, "f1") {
		t.Errorf("def = %s / %s", with.Description, with.Parameters)
	}
	without := FinishStepDef("s", []string{"done", "escalate"}, nil)
	if strings.Contains(string(without.Parameters), `"fix"`) || strings.Contains(without.Description, "fix_id") {
		t.Errorf("a role without fix offers it: %s / %s", without.Description, without.Parameters)
	}
}

func TestEditIsDroppedWhenTheContextIsCancelledBeforeTheRename(t *testing.T) {
	ws := newWorkspace(t, "f.txt")
	path := ws.write("f.txt", "one\ntwo\n")
	ctx, cancel := context.WithCancel(context.Background())
	beforeRecheck = cancel // the step times out after the temp file is written
	defer func() { beforeRecheck = func() {} }()

	_, err := ws.files.Edit().Run(ctx, json.RawMessage(`{"file":"f.txt","old":"one","new":"1"}`))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "one\ntwo\n" {
		t.Errorf("content = %q, the edit was made after the cancel", got)
	}
	entries, _ := os.ReadDir(ws.root)
	if len(entries) != 2 { // f.txt and secret/: the temp file is removed
		t.Errorf("leftovers: %v", entries)
	}
}
