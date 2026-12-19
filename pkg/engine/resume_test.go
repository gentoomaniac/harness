package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

const twoSteps = `
name: resume
steps:
  - id: first
    kind: command
    command: echo one
  - id: second
    kind: command
    command: cat later.txt
    expect: {contains: 'ready'}
`

func TestResumeRerunsTheFailedStepWithANewAttempt(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusStopped {
		t.Fatalf("outcome = %+v", outcome)
	}
	ws.write("later.txt", "ready\n") // what the person fixed

	resumed := ws.engineOn(run, twoSteps)
	outcome, err := resumed.Resume(context.Background())
	if err != nil || outcome.Status != rundir.StatusDone {
		t.Fatalf("Resume = %+v, %v", outcome, err)
	}
	state := loadState(t, run)
	if state.Counters["first"].Attempts != 1 || state.Counters["second"].Attempts != 2 {
		t.Errorf("counters = %+v", state.Counters)
	}
	if readFile(t, run.OutputPath("second", 1, ".log")) == readFile(t, run.OutputPath("second", 2, ".log")) {
		t.Error("the second attempt must not overwrite the first log")
	}
	if got := countType(eventTypes(t, run), "resume"); got != 1 {
		t.Errorf("resume events = %d", got)
	}
}

func TestResumeRefusesAFinishedRun(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(`
name: done
steps:
  - id: a
    kind: command
    command: echo hi
`)
	mustRun(t, engine)
	_, err := ws.engineOn(run, "name: done\nsteps:\n  - id: a\n    kind: command\n    command: echo hi\n").Resume(context.Background())
	if err == nil || !strings.Contains(err.Error(), "is done and cannot be resumed") {
		t.Errorf("err = %v", err)
	}
}

func TestResumeRefusesAChangedSheet(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	changed := strings.Replace(twoSteps, "echo one", "echo 1", 1)
	_, err := ws.engineOn(run, changed).Resume(context.Background())
	if err == nil || !strings.Contains(err.Error(), "changed since run") {
		t.Errorf("err = %v", err)
	}
}

func TestRunRefusesAStartedRun(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	_, err := ws.engineOn(run, twoSteps).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "already started") {
		t.Errorf("err = %v", err)
	}
}

func TestResumeRefusesWhileAnotherProcessHoldsTheLock(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	other, _ := rundir.Open(ws.root, ws.cfg.Workspace.Deny, run.ID)
	if err := other.Lock(); err != nil {
		t.Fatal(err)
	}
	defer other.Unlock()
	_, err := ws.engineOn(run, twoSteps).Resume(context.Background())
	if err == nil || !strings.Contains(err.Error(), "locked by another harness process") {
		t.Errorf("err = %v", err)
	}
}
