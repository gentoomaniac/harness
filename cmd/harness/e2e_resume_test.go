package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// signal sends sig to the process.
func (b *background) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := b.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

// waitForFile polls until the file exists.
func (p *project) waitForFile(name string) {
	p.t.Helper()
	p.waitUntil(name+" to appear", func() bool {
		_, err := os.Stat(filepath.Join(p.dir, name))
		return err == nil
	})
}

// waitUntil polls until done reports true.
func (p *project) waitUntil(what string, done func() bool) {
	p.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			p.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestInterruptedRunLeavesTheJobAndResumeJudgesIt(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(2), 0o644)
	run := p.start("run", "sheet.yaml")
	run.waitForOutput(t, "job started")
	run.signal(t, syscall.SIGINT)
	if code := run.wait(t); code != 4 {
		t.Fatalf("exit %d, want 4 (interrupted)\n%s", code, run.stdout.String())
	}
	id := runID(t, run.stdout.String())
	wantContains(t, "output", run.stdout.String(), "interrupted", "harness resume "+id)

	status, _, _ := p.harness("status", id)
	wantContains(t, "status", status, "waiting_job", "no harness process drives it", "harness resume "+id, "step      2/3  job  long_command")

	// The job is in its own session: it finishes although the run was interrupted.
	p.waitForFile("job.done")
	stdout, stderr, code := p.harness("resume", id)
	if code != 0 {
		t.Fatalf("resume exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "resume output", stdout, "run resumed", "job status done", "[fix] ok", "run ended: done", "result: done, exit code 0")
	if got := p.read("greeting.txt"); got != "goodbye\n" {
		t.Errorf("greeting.txt = %q", got)
	}
	if status, _, _ := p.harness("status", id); !strings.Contains(status, "status    done") {
		t.Errorf("status after resume:\n%s", status)
	}
}

func TestResumeRefusesWhatTheEngineRefuses(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(1), 0o644)
	stdout, _, _ := p.harness("run", "sheet.yaml")
	id := runID(t, stdout)

	_, stderr, code := p.harness("resume", id)
	if code != 1 {
		t.Errorf("resume of a done run: exit %d", code)
	}
	wantContains(t, "stderr", stderr, "is done and cannot be resumed")

	if _, stderr, code := p.harness("resume", "20000101-000000"); code != 1 {
		t.Errorf("resume of an unknown run: exit %d, %s", code, stderr)
	}
}

func TestResumeRefusesAChangedSheet(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", `name: stops
steps:
  - id: broken
    kind: command
    command: "false"
`, 0o644)
	stdout, _, code := p.harness("run", "sheet.yaml")
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	id := runID(t, stdout)
	p.write("sheet.yaml", `name: stops
steps:
  - id: broken
    kind: command
    command: echo fixed
`, 0o644)
	_, stderr, code := p.harness("resume", id)
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	wantContains(t, "stderr", stderr, "changed since run "+id+" started")
}

func TestResumeOfARunAnotherProcessDrivesSaysSo(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(2), 0o644)
	run := p.start("run", "sheet.yaml")
	run.waitForOutput(t, "job started")
	id := runID(t, run.stdout.String())

	_, stderr, code := p.harness("resume", id)
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	wantContains(t, "stderr", stderr, "locked by another harness process")
	if status, _, _ := p.harness("status", id); strings.Contains(status, "no harness process") {
		t.Errorf("status of a driven run:\n%s", status)
	}
	if code := run.wait(t); code != 0 {
		t.Errorf("run exit %d", code)
	}
}
