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

// TestTriageExampleRuns runs examples/triage with its replay model: a failing step is fixed
// after a triage call, and an edit_from_words step edits a file, checked by its verify.
func TestTriageExampleRuns(t *testing.T) {
	work := t.TempDir()
	if out, err := exec.Command("cp", "-a", "../../examples/triage/.", work).CombinedOutput(); err != nil {
		t.Fatalf("copy the example: %v\n%s", err, out)
	}
	p := &project{t: t, dir: work}

	plan, _, code := p.harness("run", "sheet.yaml", "--dry-run")
	if code != 0 {
		t.Fatalf("dry run exit %d\n%s", code, plan)
	}
	wantContains(t, "plan", plan, "model: replay via replay", "edit_from_words steps: retitle")

	stdout, stderr, code := p.harness("run", "sheet.yaml")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "stdout", stdout, "triage: fix make-ok", "[retitle] ok", "result: done, exit code 0")
	if got := p.read("state.txt"); got != "ok\n" {
		t.Errorf("state.txt = %q", got)
	}
	if got := p.read("page.txt"); !strings.HasPrefix(got, "Title: final\n") {
		t.Errorf("page.txt = %q", got)
	}
	records, _ := filepath.Glob(filepath.Join(work, "harness", "runs", "*", "model", "*.json"))
	if len(records) != 2 {
		t.Errorf("model records = %v, want one for the triage and one for the edit", records)
	}
}
