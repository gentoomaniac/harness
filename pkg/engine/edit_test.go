package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

func editSheet(file, old, new string) string {
	return `
name: edit
steps:
  - id: edit
    kind: edit
    file: ` + file + `
    old: '` + old + `'
    new: '` + new + `'
    verify:
      command: cat ` + file + `
      expect: {contains: 'two'}
`
}

func TestEditReplacesTheOneOccurrenceAndKeepsTheMode(t *testing.T) {
	ws := newWorkspace(t)
	path := ws.write("f.txt", "one\nkeep\n")
	if err := os.Chmod(path, 0o750); err != nil {
		t.Fatal(err)
	}
	engine, _ := ws.engine(editSheet("f.txt", "one", "two"))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := ws.read("f.txt"); got != "two\nkeep\n" {
		t.Errorf("content = %q", got)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o750 {
		t.Errorf("mode = %v", info.Mode())
	}
}

func TestEditFailures(t *testing.T) {
	tests := []struct {
		name, content, file, want string
	}{
		{"not found", "nothing\n", "f.txt", "occurs 0 times"},
		{"twice", "one one\n", "f.txt", "occurs 2 times"},
		{"missing file", "", "missing.txt", "no such file"},
		{"outside workspace", "", "../outside.txt", "outside the workspace"},
		{"denied", "", "secret/key.txt", "denied path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := newWorkspace(t)
			ws.write("f.txt", tt.content)
			ws.write("secret/key.txt", "one\n")
			engine, _ := ws.engine(editSheet(tt.file, "one", "two"))
			outcome := mustRun(t, engine)
			if outcome.Reason != "edit_failed" {
				t.Fatalf("outcome = %+v", outcome)
			}
			if incident := readFile(t, outcome.Incident); !strings.Contains(incident, tt.want) {
				t.Errorf("incident lacks %q:\n%s", tt.want, incident)
			}
			if got := ws.read("f.txt"); got != tt.content {
				t.Errorf("file changed: %q", got)
			}
		})
	}
}

func TestEditOfALinkChangesItsTargetAndKeepsTheLink(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("real.txt", "one\n")
	// pathguard resolves the link, so the edit lands on the real file; tools.ReplaceOnce opens
	// the resolved path with openat2, which refuses a link swapped in after that.
	if err := os.Symlink("real.txt", filepath.Join(ws.root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	engine, _ := ws.engine(editSheet("link.txt", "one", "two"))
	mustRun(t, engine)
	if got := ws.read("real.txt"); got != "two\n" {
		t.Errorf("a link inside the workspace resolves to its target: %q", got)
	}
	if info, _ := os.Lstat(filepath.Join(ws.root, "link.txt")); info.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced by a file")
	}
}

func TestEditVerifyFailureFailsTheStep(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("f.txt", "one\n")
	engine, _ := ws.engine(editSheet("f.txt", "one", "three"))
	outcome := mustRun(t, engine)
	if outcome.Reason != "expect_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestCommitCommitsOnlyTheNamedFiles(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.write("a.txt", "a\n")
	ws.write("b.txt", "b\n")
	ws.git("add", "-N", "b.txt") // known to git, but not named by the step
	engine, _ := ws.engine(`
name: commit
steps:
  - id: commit
    kind: commit
    files: [a.txt]
    message: add a
`)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if files := ws.git("show", "--name-only", "--format=%s", "HEAD"); files != "add a\n\na.txt" {
		t.Errorf("commit = %q", files)
	}
	if got := ws.git("status", "--short"); !strings.Contains(got, "b.txt") || strings.Contains(got, "a.txt") {
		t.Errorf("b.txt must stay uncommitted, a.txt be committed: %q", got)
	}
}

func TestCommitFailureIsAStepFailure(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.write("a.txt", "a\n")
	engine, _ := ws.engine(`
name: commit
steps:
  - id: commit
    kind: commit
    files: [a.txt, ../outside.txt]
    message: add a
`)
	outcome := mustRun(t, engine)
	if outcome.Reason != "refused" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := ws.git("status", "--short"); !strings.Contains(got, "?? a.txt") {
		t.Errorf("a.txt must stay uncommitted: %q", got)
	}
}
