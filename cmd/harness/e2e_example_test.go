package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestHelloExampleRuns copies examples/hello to a temp folder and runs it with the built binary,
// so the example in the docs cannot rot.
func TestHelloExampleRuns(t *testing.T) {
	work := t.TempDir()
	if out, err := exec.Command("cp", "-a", "../../examples/hello/.", work).CombinedOutput(); err != nil {
		t.Fatalf("copy the example: %v\n%s", err, out)
	}
	p := &project{t: t, dir: work}

	plan, _, code := p.harness("run", "sheet.yaml", "--dry-run")
	if code != 0 {
		t.Fatalf("dry run exit %d\n%s", code, plan)
	}
	wantContains(t, "plan", plan, "3 steps", "start: ./job.sh run 2", "edit notes.txt")

	stdout, stderr, code := p.harness("run", "sheet.yaml")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "stdout", stdout, "run ended: done", "result: done, exit code 0")
	notes, err := os.ReadFile(filepath.Join(work, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(notes), "final") {
		t.Errorf("notes.txt = %q", notes)
	}
}
