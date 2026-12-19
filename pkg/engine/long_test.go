package engine

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gentoomaniac/local-harness/pkg/execx"
	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

// longSheet is a sheet with one long_command step on the fake runner. start is the arguments of
// `fakerun.sh full`; extra is more fields of the step.
func longSheet(start, extra string) string {
	return `
name: long
steps:
  - id: full-run
    kind: long_command
    command: ./fakerun.sh full ` + start + `
    status: ./fakerun.sh status
    status_id: '^STATUS run=(\S+)'
    fresh: true
    done: '^STATUS run=\S+ mode=full 3/3 ok; next: done$'
    fail: ['^STATUS run=\S+ STALE', '^FAIL ']
    poll: 100ms
    settle: 400ms
    timeout: 30s
` + extra
}

// runAsync runs the engine in a goroutine; the outcome arrives on the channel.
func runAsync(t *testing.T, e *Engine) <-chan Outcome {
	done := make(chan Outcome, 1)
	go func() {
		outcome, err := e.Run(context.Background())
		if err != nil {
			t.Error(err)
		}
		done <- outcome
	}()
	return done
}

func (w *workspace) seedRunner(id, phase string) {
	w.t.Helper()
	w.write("fakerun.state", "id="+id+"\nphase="+phase+"\n")
}

// waitFor polls a condition for up to ten seconds.
func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func jobOf(t *testing.T, run *rundir.Run) *rundir.JobState {
	t.Helper()
	state, err := run.LoadState()
	if err != nil || state.Job == nil {
		return nil
	}
	return state.Job
}

func TestLongCommandRunsToDone(t *testing.T) {
	ws := newWorkspace(t)
	triager := &fakeTriager{}
	engine, run := ws.engine(longSheet("0.3", "    expect: {contains: 'finished: done'}\n"), func(o *Options) { o.Triage = triager })
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if triager.calls() != 0 {
		t.Errorf("the model was called %d times", triager.calls())
	}
	if code, ok, err := execx.ReadExit(run.OutputPath("full-run", 1, ".exit")); err != nil || !ok || code != 0 {
		t.Errorf("exit file = %d, %v, %v", code, ok, err)
	}
	types := eventTypes(t, run)
	if countType(types, "job_start") != 1 || countType(types, "job_end") != 1 || countType(types, "job_status") < 1 {
		t.Errorf("events = %v", types)
	}
	if state := loadState(t, run); state.Job != nil || state.Status != rundir.StatusDone {
		t.Errorf("state = %+v", state)
	}
}

func TestLongCommandStateSaysWaitingJobRightAfterTheStart(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(longSheet("1", ""))
	done := runAsync(t, engine)
	waitFor(t, "waiting_job", func() bool { return jobOf(t, run) != nil })
	state := loadState(t, run)
	if state.Status != rundir.StatusWaitingJob || state.Job.PID == 0 || !strings.HasSuffix(state.Job.ExitPath, "full-run-1.exit") {
		t.Errorf("state = %+v job = %+v", state, state.Job)
	}
	if outcome := <-done; outcome.Status != rundir.StatusDone {
		t.Errorf("outcome = %+v", outcome)
	}
}

func TestLongCommandExpectChecksTheJobsOwnLog(t *testing.T) {
	ws := newWorkspace(t)
	engine, _ := ws.engine(longSheet("0.2", "    expect: {contains: 'never printed'}\n"))
	outcome := mustRun(t, engine)
	if outcome.Reason != "expect_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "run-") || !strings.Contains(incident, "never printed") {
		t.Errorf("incident:\n%s", incident)
	}
}

func TestLongCommandTimeoutStopsTheJob(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(strings.Replace(longSheet("30", ""), "timeout: 30s", "timeout: 400ms", 1))
	done := runAsync(t, engine)
	var job rundir.JobState
	waitFor(t, "the job", func() bool {
		if j := jobOf(t, run); j != nil {
			job = *j
			return true
		}
		return false
	})
	outcome := <-done
	if outcome.Reason != "timeout" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if execx.Alive(job.Job) {
		t.Error("the wrapper is still alive after the timeout")
	}
}

func TestLongCommandKilledWrapperIsReasonKilled(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(longSheet("1", ""))
	done := runAsync(t, engine)
	var pid int
	waitFor(t, "the job", func() bool {
		if j := jobOf(t, run); j != nil {
			pid = j.PID
			return true
		}
		return false
	})
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if outcome := <-done; outcome.Reason != "killed" {
		t.Errorf("outcome = %+v", outcome)
	}
}

func TestLongCommandRefusedCommandFailsBeforeStarting(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(strings.Replace(longSheet("1", ""), "./fakerun.sh status", "ls", 1))
	outcome := mustRun(t, engine)
	if outcome.Reason != "refused" || countType(eventTypes(t, run), "job_start") != 0 {
		t.Errorf("outcome = %+v", outcome)
	}
}

func TestLongCommandRetryUsesAFreshExitPath(t *testing.T) {
	ws := newWorkspace(t)
	ws.seedRunner("old", "done")
	engine, run := ws.engine(longSheet("0.2 done sameid", "    on_fail: retry\n    retries: 1\n"))
	outcome := mustRun(t, engine)
	if outcome.Reason != "stale_or_not_fresh" {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, attempt := range []int{1, 2} {
		if _, ok, _ := execx.ReadExit(run.OutputPath("full-run", attempt, ".exit")); !ok {
			t.Errorf("attempt %d has no exit file of its own", attempt)
		}
	}
}

func TestLongCommandWithoutFreshAcceptsAnyDone(t *testing.T) {
	ws := newWorkspace(t)
	ws.seedRunner("old", "done")
	sheet := strings.Replace(longSheet("0.2 done sameid", ""), "    fresh: true\n", "", 1)
	engine, _ := ws.engine(sheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Errorf("outcome = %+v", outcome)
	}
}
