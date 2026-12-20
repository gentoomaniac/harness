package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/gentoomaniac/harness/pkg/report"
)

// Report is `harness report`: it builds the report of a run (the latest when id is empty) from
// its state and journal, prints it as Markdown or JSON, and stores it as report.md when no
// harness drives the run. A live run writes its own report.md when it ends, under its lock; a
// second writer here could replace it with an older one.
func (e Env) Report(id string, asJSON bool) error {
	run, err := e.openRun(id)
	if err != nil {
		return err
	}
	// The lock comes first: a run that ends while the report is built would write its own
	// report.md, and this one, older, must not replace it.
	saved := run.Lock() == nil
	if saved {
		defer run.Unlock()
	} else if !run.Locked() {
		return fmt.Errorf("run %s: cannot take its lock", run.ID)
	}
	rep, err := report.BuildForRun(context.Background(), run, time.Now())
	if err != nil {
		return err
	}
	if saved {
		if err := report.Write(run, rep); err != nil {
			return err
		}
	}
	if !saved {
		fmt.Fprintf(e.Stderr, "run %s is live: report not saved (a running harness writes report.md when the run ends)\n", run.ID)
	}
	if asJSON {
		return writeJSON(e.Stdout, rep)
	}
	if !saved {
		fmt.Fprintln(e.Stdout, "**Live, not saved:** a harness drives this run, so report.md was not written.")
		fmt.Fprintln(e.Stdout)
	}
	_, err = fmt.Fprint(e.Stdout, rep.Markdown())
	return err
}

// writeJSON prints value as indented JSON in which every non-ASCII character that is not
// printable (format and bidirectional controls, separators, unassigned code points) is a
// \uXXXX escape, so text from a model or a command cannot hide or reorder what a terminal
// shows. encoding/json already escapes the ASCII controls.
func writeJSON(out io.Writer, value any) error {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return err
	}
	var escaped strings.Builder
	for _, r := range encoded.String() {
		switch {
		case r < 0x80 || unicode.IsPrint(r):
			escaped.WriteRune(r)
		case r > 0xFFFF:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&escaped, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&escaped, `\u%04x`, r)
		}
	}
	_, err := io.WriteString(out, escaped.String())
	return err
}
