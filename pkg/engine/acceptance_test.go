package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/gentoomaniac/local-harness/pkg/execx"
	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

// The acceptance tests of the requirements (docs/requirements.md, acceptance tests 1, 2 and 5)
// on the fake runner in testdata/fakerun.sh.

// AT 1: a status that already says done for an old run must not pass the new run.
func TestAT1StaleDoneStatusIsNotAcceptedForTheNewRun(t *testing.T) {
	ws := newWorkspace(t)
	ws.seedRunner("old-run", "done")
	engine, run := ws.engine(longSheet("0.3", ""))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	events, err := run.ReadEvents()
	if err != nil {
		t.Fatal(err)
	}
	baseline, acceptedID := "", ""
	for _, event := range events {
		switch event["type"] {
		case "job_start":
			baseline, _ = event["baseline_id"].(string)
		case "job_status":
			if event["verdict"] == "done" {
				acceptedID, _ = event["id"].(string)
			}
		}
	}
	if baseline != "old-run" || acceptedID == "" || acceptedID == "old-run" {
		t.Errorf("baseline = %q, accepted id = %q", baseline, acceptedID)
	}
}

func TestAT1RunnerThatKeepsItsIdIsStaleOrNotFresh(t *testing.T) {
	ws := newWorkspace(t)
	ws.seedRunner("old-run", "done")
	engine, _ := ws.engine(longSheet("0.2 done sameid", ""))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusStopped || outcome.Reason != "stale_or_not_fresh" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "may reuse ids") {
		t.Errorf("incident:\n%s", incident)
	}
}

// AT 2: STALE before the start is the state the new run replaces; STALE with a new id after
// the start is a failure.
func TestAT2StaleBeforeTheStartIsNotAnEscalation(t *testing.T) {
	ws := newWorkspace(t)
	ws.seedRunner("old-run", "stale")
	engine, _ := ws.engine(longSheet("0.3", ""))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestAT2StaleWithANewIdAfterTheStartFails(t *testing.T) {
	ws := newWorkspace(t)
	ws.seedRunner("old-run", "done")
	engine, _ := ws.engine(longSheet("0.3 stale", ""))
	outcome := mustRun(t, engine)
	if outcome.Reason != "job_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "STALE code changed") {
		t.Errorf("incident:\n%s", incident)
	}
}

// AT 5: the harness dies while a job runs; the job keeps running and a resume re-attaches.
func TestAT5ResumeReattachesToARunningJob(t *testing.T) {
	ws := newWorkspace(t)
	triager := &fakeTriager{}
	engine, run := ws.engine(longSheet("2", ""), func(o *Options) { o.Triage = triager })
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() {
		_, err := engine.Run(ctx)
		errs <- err
	}()
	waitFor(t, "the job", func() bool { return jobOf(t, run) != nil })
	job := *jobOf(t, run)
	cancel() // the harness "dies"
	if err := <-errs; err != context.Canceled {
		t.Fatalf("Run err = %v", err)
	}
	if state := loadState(t, run); state.Status != rundir.StatusWaitingJob || state.Job == nil {
		t.Fatalf("state after the cancel = %+v", state)
	}
	if !execx.Alive(job.Job) {
		t.Fatal("the job must keep running")
	}

	resumed := ws.engineOn(run, longSheet("2", ""), func(o *Options) { o.Triage = triager })
	outcome, err := resumed.Resume(context.Background())
	if err != nil || outcome.Status != rundir.StatusDone {
		t.Fatalf("Resume = %+v, %v", outcome, err)
	}
	types := eventTypes(t, run)
	if countType(types, "job_start") != 1 || countType(types, "resume") != 1 {
		t.Errorf("events = %v", types)
	}
	if loadState(t, run).Counters["full-run"].Attempts != 1 {
		t.Error("a re-attached job stays attempt 1")
	}
	if triager.calls() != 0 {
		t.Errorf("the model was called %d times while waiting", triager.calls())
	}
}

func TestAT5ResumeReadsTheExitFileOfAJobThatEndedMeanwhile(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(longSheet("0.3", ""))
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() {
		_, err := engine.Run(ctx)
		errs <- err
	}()
	waitFor(t, "the job", func() bool { return jobOf(t, run) != nil })
	exitPath := jobOf(t, run).ExitPath
	cancel()
	<-errs
	waitFor(t, "the exit file", func() bool {
		_, found, _ := execx.ReadExit(exitPath)
		return found
	})

	outcome, err := ws.engineOn(run, longSheet("0.3", "")).Resume(context.Background())
	if err != nil || outcome.Status != rundir.StatusDone {
		t.Fatalf("Resume = %+v, %v", outcome, err)
	}
}
