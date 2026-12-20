package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestApplyFixesThenStartsALinkedFollowUpRun drives the built binary: the fix is committed, the
// parent ends done and names the follow-up run, which runs in the background and names its parent.
func TestApplyFixesThenStartsALinkedFollowUpRun(t *testing.T) {
	p := newProject(t)
	for _, args := range [][]string{
		{"init", "-q"}, {"add", "."}, {"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "baseline"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = p.dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	p.write("fixes.json", `{"steps": [{"id": "hi", "kind": "edit", "file": "greeting.txt", "old": "hello", "new": "goodbye"}]}`, 0o644)
	p.write("next.yaml", "name: next\nsteps:\n  - id: again\n    kind: command\n    command: echo again\n", 0o644)
	p.write("sheet.yaml", "name: fix\nsteps:\n  - id: fix\n    kind: apply_fixes\n    fixes: fixes.json\n    then: next.yaml\n", 0o644)

	stdout, stderr, code := p.harness("run", "sheet.yaml")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "stdout", stdout, "follow-up run ", "result: done, exit code 0")
	parent := runID(t, stdout)
	status, _, _ := p.harness("status", parent)
	followup := ""
	for _, line := range strings.Split(status, "\n") {
		if rest, ok := strings.CutPrefix(line, "followup  "); ok {
			followup = strings.TrimSpace(rest)
		}
	}
	if followup == "" {
		t.Fatalf("status shows no follow-up:\n%s", status)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		child, _, _ := p.harness("status", followup)
		if strings.Contains(child, "status    done") {
			wantContains(t, "child status", child, "parent    "+parent)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the follow-up run did not finish:\n%s", child)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
