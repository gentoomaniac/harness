package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

// statusScript makes ./xstatus.sh the status command of longSheet and returns the sheet. The
// script gets the body after `#!/bin/sh`; the real status is `./fakerun.sh status`.
func (w *workspace) statusScript(sheet, body string) string {
	w.t.Helper()
	w.cfg.Commands.Allow = append(w.cfg.Commands.Allow, []string{"./xstatus.sh"})
	path := w.write("xstatus.sh", "#!/bin/sh\n"+body)
	if err := os.Chmod(path, 0o755); err != nil {
		w.t.Fatal(err)
	}
	return strings.Replace(sheet, "./fakerun.sh status", "./xstatus.sh", 1)
}

// afterBaseline is the body of a status script that behaves like the real status once and then
// runs `then` for every later call.
func afterBaseline(then string) string {
	return "if [ -f .baseline-done ]; then " + then + "; fi\ntouch .baseline-done\nexec ./fakerun.sh status\n"
}

// A status that cannot be read before the start must not become the baseline: the step fails
// and no job starts.
func TestStatusThatCannotBeReadBeforeTheStartFails(t *testing.T) {
	tests := []struct{ name, body string }{
		{"exec error", ""}, // no script file at all: the allowlisted command is not there
		{"exit code 127", "exit 127\n"},
		{"output cut", "head -c 9000000 /dev/zero | tr '\\0' x\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := newWorkspace(t)
			sheet := longSheet("0.2", "")
			if tt.body == "" {
				ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"./xstatus.sh"})
				sheet = strings.Replace(sheet, "./fakerun.sh status", "./xstatus.sh", 1)
			} else {
				sheet = ws.statusScript(sheet, tt.body)
			}
			engine, run := ws.engine(sheet)
			outcome := mustRun(t, engine)
			if outcome.Reason != "status_unreliable" || countType(eventTypes(t, run), "job_start") != 0 {
				t.Errorf("outcome = %+v, events = %v", outcome, eventTypes(t, run))
			}
		})
	}
}

// After the start an unreadable status is ignored while the job runs; if it never becomes
// readable, the finished job is not accepted.
func TestStatusThatBreaksAfterTheStartIsIgnoredAndNeverMakesASuccess(t *testing.T) {
	ws := newWorkspace(t)
	sheet := ws.statusScript(longSheet("0.2", ""), afterBaseline("exit 127"))
	engine, run := ws.engine(sheet)
	outcome := mustRun(t, engine)
	if outcome.Reason != "status_unreliable" {
		t.Fatalf("outcome = %+v", outcome)
	}
	events, err := run.ReadEvents()
	if err != nil {
		t.Fatal(err)
	}
	ignored, ended := false, false
	for _, event := range events {
		ignored = ignored || (event["type"] == "job_status" && event["unreliable"] != nil)
		ended = ended || (event["type"] == "job_end" && event["exit"] == float64(0))
	}
	if !ignored || !ended {
		t.Errorf("unreliable status event = %v, job ended on its own = %v", ignored, ended)
	}
}

// A status poll never runs past the step's deadline: the expiry goes through the abort path, with
// the verdict saved before the wrapper is signalled.
func TestSlowStatusPollEndsAtTheDeadlineAndAbortsDurably(t *testing.T) {
	ws := newWorkspace(t)
	sheet := ws.statusScript(longSheet("30", ""), afterBaseline("exec sleep 30"))
	sheet = strings.Replace(sheet, "timeout: 30s", "timeout: 600ms", 1)
	engine, run := ws.engine(sheet)
	var verdictInState string
	engine.hooks.beforeAbortSignal = func() error {
		verdictInState = loadState(t, run).Job.Abort
		return nil
	}
	started := time.Now()
	outcome := mustRun(t, engine)
	if outcome.Reason != "timeout" || verdictInState != "timeout" {
		t.Errorf("outcome = %+v, verdict saved before signalling = %q", outcome, verdictInState)
	}
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Errorf("took %s: the status poll outlived the deadline", elapsed)
	}
}

// A status poll in the settle window never runs past its end either.
func TestSlowStatusPollEndsWithTheSettleWindow(t *testing.T) {
	ws := newWorkspace(t)
	sheet := ws.statusScript(longSheet("0.1", ""), afterBaseline("exec sleep 30"))
	sheet = strings.Replace(sheet, "timeout: 30s", "timeout: 1s", 1) // bounds the poll made while the job ends
	engine, _ := ws.engine(sheet)
	started := time.Now()
	outcome := mustRun(t, engine)
	if outcome.Reason != "status_unreliable" {
		t.Errorf("outcome = %+v", outcome)
	}
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Errorf("took %s: the status poll outlived the settle window", elapsed)
	}
}

// A job that ended in time is judged on its merits when the run is resumed after the deadline.
func TestLateResumeOfAJobThatEndedInTimePasses(t *testing.T) {
	ws := newWorkspace(t)
	sheet := strings.Replace(longSheet("0.2", ""), "timeout: 30s", "timeout: 1s", 1)
	engine, run := ws.engine(sheet)
	crashAfter(engine, "running")
	if _, err := engine.Run(context.Background()); !errors.Is(err, errCrash) {
		t.Fatalf("Run error = %v", err)
	}
	time.Sleep(1500 * time.Millisecond) // the job ended after 0.2 s; the deadline is past by now

	outcome, err := ws.engineOn(run, sheet).Resume(context.Background())
	if err != nil || outcome.Status != rundir.StatusDone {
		t.Errorf("Resume = %+v, %v: a job that ended in time must not fail on the late resume", outcome, err)
	}
}

// A job that ended after its deadline fails as a timeout, also when nobody was there to stop it.
func TestLateResumeOfAJobThatEndedTooLateIsATimeout(t *testing.T) {
	ws := newWorkspace(t)
	sheet := strings.Replace(longSheet("1.3", ""), "timeout: 30s", "timeout: 600ms", 1)
	engine, run := ws.engine(sheet)
	crashAfter(engine, "running")
	if _, err := engine.Run(context.Background()); !errors.Is(err, errCrash) {
		t.Fatalf("Run error = %v", err)
	}
	time.Sleep(2 * time.Second) // the job ended after about 1.3 s, past its 0.6 s deadline

	outcome, err := ws.engineOn(run, sheet).Resume(context.Background())
	if err != nil || outcome.Reason != "timeout" {
		t.Errorf("Resume = %+v, %v: a job that ended late must fail as timeout", outcome, err)
	}
}
