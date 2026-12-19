package engine

import (
	"os"
	"strings"
	"testing"

	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

// addBigLineScript adds ./bigline.sh to the workspace and the allowlist: it prints one line
// longer than the 8 MiB the engine keeps in memory, then what is in more.
func (w *workspace) addBigLineScript(more string) {
	w.t.Helper()
	w.cfg.Commands.Allow = append(w.cfg.Commands.Allow, []string{"./bigline.sh"})
	bigLine := "printf 'start '; head -c 9000000 /dev/zero | tr '\\0' x; echo ' end id=7'\n"
	path := w.write("bigline.sh", "#!/bin/sh\n"+bigLine+more)
	if err := os.Chmod(path, 0o755); err != nil {
		w.t.Fatal(err)
	}
}

func TestLastLineExpectSeesTheWholeLineOfALongOutput(t *testing.T) {
	ws := newWorkspace(t)
	ws.addBigLineScript("")
	sheet := "name: s\nsteps:\n  - id: big\n    kind: command\n    command: ./bigline.sh\n    expect:\n      last_line: '^start x+ end'\n"
	engine, _ := ws.engine(sheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v: last_line did not see the start of the line", outcome)
	}
}

// A capture must never match inside the cut first line of the kept tail.
func TestCaptureIgnoresTheCutFirstLineOfATail(t *testing.T) {
	ws := newWorkspace(t)
	ws.addBigLineScript("echo tail line\n")
	sheet := "name: s\nsteps:\n  - id: big\n    kind: command\n    command: ./bigline.sh\n    capture:\n      id: 'id=(\\d+)'\n"
	engine, _ := ws.engine(sheet)
	if outcome := mustRun(t, engine); outcome.Reason != "capture_failed" {
		t.Errorf("outcome = %+v, want capture_failed: the only match was in a cut line", outcome)
	}
}

// command_end carries the complete last line, not the piece the in-memory tail kept of it.
func TestCommandEndEventHasTheWholeLastLine(t *testing.T) {
	ws := newWorkspace(t)
	ws.addBigLineScript("")
	engine, run := ws.engine("name: s\nsteps:\n  - id: big\n    kind: command\n    command: ./bigline.sh\n")
	mustRun(t, engine)
	events, err := run.ReadEvents()
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event["type"] != rundir.EventCommandEnd {
			continue
		}
		if line, _ := event["last_line"].(string); !strings.HasPrefix(line, "start x") || !strings.HasSuffix(line, " end id=7") {
			t.Errorf("last_line is cut: %.20q ... %.20q", line, line[max(len(line)-20, 0):])
		}
	}
}

// A tail cut exactly at a line boundary has a complete first line, and a capture may match it.
func TestCaptureMatchesTheFirstLineOfATailCutAtALineBoundary(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"./boundary.sh"})
	// The kept tail is the last 8 MiB: "id=9" and the filler line add up to exactly that.
	script := "#!/bin/sh\necho junk; echo id=9; head -c 8388602 /dev/zero | tr '\\0' x; echo\n"
	if err := os.Chmod(ws.write("boundary.sh", script), 0o755); err != nil {
		t.Fatal(err)
	}
	sheet := "name: s\nsteps:\n  - id: b\n    kind: command\n    command: ./boundary.sh\n    capture:\n      id: '^id=(\\d+)'\n"
	engine, _ := ws.engine(sheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Errorf("outcome = %+v, want the capture to find id=9 in the complete first line", outcome)
	}
}
