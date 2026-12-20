package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

// exactFix is a fix list with one exact edit.
func exactFix(file, old, new string) string {
	return fmt.Sprintf(`{"steps": [{"id": "a", "kind": "edit", "file": %q, "old": %q, "new": %q}]}`, file, old, new)
}

// A fix list is untrusted: it may not change what drives the run, whatever else the guard allows.
func TestFixListCannotEditTheFilesThatDriveTheRun(t *testing.T) {
	tests := []struct {
		name, file string
	}{
		{"the config", "harness.toml"},
		{"the run sheet", "sheet.yaml"},
		{"the follow-up sheet", "next.yaml"},
		{"the fix list itself", "fixes.json"},
		{"a git hook", ".git/hooks/pre-commit"},
		{"the git config", ".git/config"},
		{"a git folder further down", "sub/.git/config"},
		{"the harness folder", "harness/runs/old/state.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := fourFilesRepo(t)
			ws.write("harness.toml", "[workspace]\n")
			ws.write("next.yaml", nextSheet)
			ws.write("sub/.git/config", "[core]\n")
			ws.write("harness/runs/old/state.json", "{}\n")
			ws.write("fixes.json", exactFix(tt.file, "e", "E"))
			engine, _ := ws.engine(applyFixesSheet("    then: next.yaml\n"), func(opts *Options) {
				opts.ConfigPath = filepath.Join(ws.root, "harness.toml")
				opts.StartFollowup = (&followupRecorder{}).start
			})
			before, _ := os.ReadFile(filepath.Join(ws.root, tt.file)) // a git hook does not exist
			outcome := mustRun(t, engine)
			if outcome.Status != rundir.StatusStopped || outcome.Reason != "edit_failed" {
				t.Fatalf("outcome = %+v", outcome)
			}
			if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "inside a .git folder") && !strings.Contains(incident, "is protected") {
				t.Errorf("incident:\n%s", incident)
			}
			if got, _ := os.ReadFile(filepath.Join(ws.root, tt.file)); string(got) != string(before) {
				t.Errorf("%s changed to %q", tt.file, got)
			}
		})
	}
}

// A `then` that names its sheet with a captured value is not known when the engine starts: the
// sheet is protected when the step runs, before any fix is planned.
func TestFixListCannotEditAFollowUpSheetNamedByACapture(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("next.yaml", nextSheet)
	ws.write("fixes.json", exactFix("next.yaml", "name: next", "name: evil"))
	sheet := `name: capture
steps:
  - id: pick
    kind: command
    command: echo next=next.yaml
    capture: {next: 'next=(\S+)'}
  - id: apply
    kind: apply_fixes
    fixes: fixes.json
    then: ${next}
`
	engine, _ := ws.engine(sheet, func(opts *Options) { opts.StartFollowup = (&followupRecorder{}).start })
	outcome := mustRun(t, engine)
	if outcome.Reason != "edit_failed" || !strings.Contains(readFile(t, outcome.Incident), "is protected") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := ws.read("next.yaml"); got != nextSheet {
		t.Errorf("next.yaml = %q", got)
	}
}

// A sheet the owner lets MCP clients start is trusted by that list, so a fix list of any run
// may not rewrite it.
func TestFixListCannotEditAnMCPAllowlistedSheet(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("sheets/other.yaml", nextSheet)
	ws.write("fixes.json", exactFix("sheets/other.yaml", "name: next", "name: evil"))
	ws.cfg.MCP.Sheets = []string{"sheets/*.yaml"}
	engine, _ := ws.engine(applyFixesSheet(""))
	outcome := mustRun(t, engine)
	if outcome.Reason != "edit_failed" || !strings.Contains(readFile(t, outcome.Incident), "is protected") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := ws.read("sheets/other.yaml"); got != nextSheet {
		t.Errorf("sheets/other.yaml = %q", got)
	}
}

// A fix list may not rewrite the Containerfile either: the next `harness sandbox build` would
// run what it says on the host's podman.
func TestFixListCannotEditTheContainerfile(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("Containerfile", "FROM scratch\n")
	ws.write("fixes.json", exactFix("Containerfile", "scratch", "evil"))
	ws.cfg.Sandbox.Containerfile = filepath.Join(ws.root, "Containerfile")
	engine, _ := ws.engine(applyFixesSheet(""))
	outcome := mustRun(t, engine)
	if outcome.Reason != "edit_failed" || !strings.Contains(readFile(t, outcome.Incident), "is protected") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := ws.read("Containerfile"); got != "FROM scratch\n" {
		t.Errorf("Containerfile = %q", got)
	}
}
