package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDetachReturnsAtOnceAndTheRunFinishesInTheBackground(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(3), 0o644)
	began := time.Now()
	stdout, stderr, code := p.harness("run", "sheet.yaml", "--detach")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	if took := time.Since(began); took > 2500*time.Millisecond {
		t.Errorf("--detach took %s, the job needs 3 s", took)
	}
	id := runID(t, stdout)
	wantContains(t, "stdout", stdout, "harness.log", "harness tail -f "+id)

	status, _, _ := p.harness("status", id)
	wantContains(t, "status", status, "run       "+id)
	if strings.Contains(status, "no harness process") {
		t.Errorf("a detached run is driven:\n%s", status)
	}

	// tail -f follows the background run to its end.
	follower := p.start("tail", "-f", id)
	if code := follower.wait(t); code != 0 {
		t.Errorf("tail -f exit %d\n%s", code, follower.stdout.String())
	}
	wantContains(t, "tail -f", follower.stdout.String(), "run ended: done")

	log, err := os.ReadFile(filepath.Join(p.dir, "harness", "runs", id, "harness.log"))
	if err != nil {
		t.Fatal(err)
	}
	wantContains(t, "harness.log", string(log), "run "+id, "result: done, exit code 0")
	if got := p.read("greeting.txt"); got != "goodbye\n" {
		t.Errorf("greeting.txt = %q", got)
	}
	if status, _, _ := p.harness("status", id); !strings.Contains(status, "status    done") {
		t.Errorf("status:\n%s", status)
	}
}

func TestDetachRefusesABadSheetWithoutLeavingARunFolder(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", `name: model
steps:
  - id: ask
    kind: edit_from_words
    instruction: change the greeting
    files: [greeting.txt]
    verify: {command: "true"}
`, 0o644)
	_, stderr, code := p.harness("run", "sheet.yaml", "--detach")
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	wantContains(t, "stderr", stderr, "is not supported yet")
	if entries, _ := os.ReadDir(filepath.Join(p.dir, "harness", "runs")); len(entries) > 0 {
		t.Errorf("run folders left: %v", entries)
	}
}
