package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/local-harness/pkg/execx"
	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

var errCrash = errors.New("injected crash")

// crashAfter makes the engine stop, like a crash, at the given launch stage.
func crashAfter(e *Engine, stage string) {
	e.hooks.afterLaunchStage = func(got string) error {
		if got == stage {
			return errCrash
		}
		return nil
	}
}

// starts counts the jobs of the fake runner that really started.
func (w *workspace) starts() int {
	w.t.Helper()
	content, err := os.ReadFile(w.root + "/fakerun.starts")
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return len(strings.Fields(string(content)))
}

// A crash at any point of the launch must never leave two jobs, and never lose one that may have
// run. Before the state says `releasing` the go file cannot exist, so the attempt is abandoned
// and run again: exactly one job. From `releasing` on the job may have run, so it is judged, not
// replaced: a job that never got its go file ends as `killed` (no second job starts).
func TestLaunchHandshakeCrashPoints(t *testing.T) {
	tests := []struct {
		stage string
		// What the state says after the crash.
		phase  rundir.JobPhase
		hasPID bool
		goFile bool
		// wantReason is the failure after the resume; "" means the job ran to done.
		wantReason  string
		wantAttempt int
		wantStarts  int
		// settle lets a wrapper that never got its go file give up before the resume.
		settle bool
	}{
		{stage: "launching", phase: rundir.JobLaunching, wantAttempt: 2, wantStarts: 1, settle: true},
		{stage: "started", phase: rundir.JobLaunching, wantAttempt: 2, wantStarts: 1, settle: true},
		{stage: "recorded", phase: rundir.JobStarted, hasPID: true, wantAttempt: 2, wantStarts: 1, settle: true},
		{stage: "recorded", phase: rundir.JobStarted, hasPID: true, wantAttempt: 2, wantStarts: 1}, // the wrapper still waits: it is killed
		// The go file was not created, or is lost with the crash: the job may have run, so the
		// resume judges it and never starts another.
		{stage: "releasing", phase: rundir.JobReleasing, hasPID: true, wantReason: "killed", wantAttempt: 1, settle: true},
		{stage: "releasing", phase: rundir.JobReleasing, hasPID: true, wantReason: "killed", wantAttempt: 1},
		{stage: "released", phase: rundir.JobReleasing, hasPID: true, goFile: true, wantAttempt: 1, wantStarts: 1},
		{stage: "running", phase: rundir.JobRunning, hasPID: true, goFile: true, wantAttempt: 1, wantStarts: 1},
	}
	for _, tt := range tests {
		name := tt.stage
		if !tt.settle {
			name += "-wrapper-alive"
		}
		t.Run(name, func(t *testing.T) {
			ws := newWorkspace(t)
			sheet := longSheet("0.5", "")
			engine, run := ws.engine(sheet, func(o *Options) { o.JobGoTimeout = 400 * time.Millisecond })
			crashAfter(engine, tt.stage)
			if _, err := engine.Run(context.Background()); !errors.Is(err, errCrash) {
				t.Fatalf("Run error = %v", err)
			}

			job := loadState(t, run).Job
			if job == nil || job.Phase != tt.phase || (job.PID != 0) != tt.hasPID {
				t.Fatalf("job after the crash = %+v", job)
			}
			if _, err := os.Lstat(job.GoPath); (err == nil) != tt.goFile {
				t.Errorf("go file exists = %v, want %v", err == nil, tt.goFile)
			}
			if tt.settle {
				time.Sleep(700 * time.Millisecond)
			}

			outcome, err := ws.engineOn(run, sheet).Resume(context.Background())
			if err != nil {
				t.Fatalf("Resume = %+v, %v", outcome, err)
			}
			if tt.wantReason == "" && outcome.Status != rundir.StatusDone || outcome.Reason != tt.wantReason {
				t.Errorf("Resume = %+v, want reason %q", outcome, tt.wantReason)
			}
			if got := ws.starts(); got != tt.wantStarts {
				t.Errorf("%d jobs ran, want %d", got, tt.wantStarts)
			}
			if got := loadState(t, run).Counters["full-run"].Attempts; got != tt.wantAttempt {
				t.Errorf("attempts = %d, want %d", got, tt.wantAttempt)
			}
			if abandoned := countType(eventTypes(t, run), "job_abandoned"); (abandoned == 1) != (tt.wantAttempt == 2) {
				t.Errorf("job_abandoned events = %d", abandoned)
			}
			if !tt.settle && execx.Alive(job.Job) {
				t.Error("the unreleased wrapper was left alive")
			}
		})
	}
}

// The verdict of a stopped job is saved before the wrapper is signalled, so a crash right there
// cannot turn it into a success: the job here still ends with exit 0 and a done status.
func TestAbortVerdictIsSavedBeforeSignallingAndWinsOnResume(t *testing.T) {
	ws := newWorkspace(t)
	sheet := strings.Replace(longSheet("1", ""), "timeout: 30s", "timeout: 300ms", 1)
	engine, run := ws.engine(sheet)
	var verdictInState string
	engine.hooks.beforeAbortSignal = func() error {
		verdictInState = loadState(t, run).Job.Abort
		return errCrash
	}
	if _, err := engine.Run(context.Background()); !errors.Is(err, errCrash) {
		t.Fatalf("Run error = %v", err)
	}
	if verdictInState != "timeout" {
		t.Fatalf("abort in state.json at signal time = %q", verdictInState)
	}

	// Nobody signalled the job: it finishes on its own, successfully.
	waitFor(t, "the job to finish", func() bool { return ws.read("fakerun.state") == "id="+idOf(ws)+"\nphase=done\n" })
	outcome, err := ws.engineOn(run, sheet).Resume(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Status == rundir.StatusDone || outcome.Reason != "timeout" {
		t.Errorf("outcome = %+v: a recorded abort must win over a later success", outcome)
	}
}

func idOf(ws *workspace) string {
	for _, line := range strings.Split(ws.read("fakerun.state"), "\n") {
		if id, ok := strings.CutPrefix(line, "id="); ok {
			return id
		}
	}
	return ""
}

// A wrapper that does not end after SIGTERM is killed when the grace period is over, instead of
// being waited for as long as the wrapper's own escalation takes.
func TestAbortKillsAWrapperThatOutlivesTheGracePeriod(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"./stubborn.sh"})
	script := ws.write("stubborn.sh", "#!/bin/sh\ntrap '' TERM\nsleep 2\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	sheet := strings.Replace(longSheet("1", ""), "./fakerun.sh full 1", "./stubborn.sh", 1)
	sheet = strings.Replace(sheet, "timeout: 30s", "timeout: 300ms", 1)
	engine, run := ws.engine(sheet, func(o *Options) { o.JobKillGrace = 200 * time.Millisecond })
	started := time.Now()
	outcome := mustRun(t, engine)
	if outcome.Reason != "timeout" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if elapsed := time.Since(started); elapsed > 1500*time.Millisecond {
		t.Errorf("took %s: the wrapper was waited for instead of killed after the grace period", elapsed)
	}
	if job := loadState(t, run).Job; job != nil {
		t.Errorf("job still in the state: %+v", job)
	}
}
