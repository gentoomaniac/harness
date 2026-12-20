package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestReportCommandPrintsAndStoresTheReport runs examples/hello and asks for its report.
func TestReportCommandPrintsAndStoresTheReport(t *testing.T) {
	work := t.TempDir()
	if out, err := exec.Command("cp", "-a", "../../examples/hello/.", work).CombinedOutput(); err != nil {
		t.Fatalf("copy the example: %v\n%s", err, out)
	}
	p := &project{t: t, dir: work}
	if stdout, stderr, code := p.harness("run", "sheet.yaml"); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}

	markdown, stderr, code := p.harness("report")
	if code != 0 {
		t.Fatalf("report exit %d\n%s", code, stderr)
	}
	wantContains(t, "report", markdown, "# Run report", "- result: `done`", "- unattended: yes", "## Summary block", "failures caught: none")
	stored, _ := filepath.Glob(filepath.Join(work, "harness", "runs", "*", "report.md"))
	if len(stored) != 1 {
		t.Errorf("report.md files = %v, want one", stored)
	}

	asJSON, stderr, code := p.harness("report", "--json")
	var decoded struct {
		Status     string `json:"status"`
		Unattended string `json:"unattended"`
	}
	if code != 0 || json.Unmarshal([]byte(asJSON), &decoded) != nil || decoded.Status != "done" || decoded.Unattended != "yes" {
		t.Errorf("report --json = %q (exit %d, %s)", asJSON, code, stderr)
	}
}
