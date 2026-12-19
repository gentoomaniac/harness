package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/local-harness/pkg/execx"
	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

// A recorded timeout is provisional: the job ended before the deadline and only its exit file
// came late, so the verdict is judged on the job's merits and the abort is noted in an event.
func TestRecordedTimeoutIsOverruledByAnExitFileInTime(t *testing.T) {
	ws := newWorkspace(t)
	sheet := strings.Replace(longSheet("1", ""), "timeout: 30s", "timeout: 300ms", 1)
	engine, run := ws.engine(sheet)
	engine.hooks.beforeAbortSignal = func() error { return errCrash }
	if _, err := engine.Run(context.Background()); !errors.Is(err, errCrash) {
		t.Fatalf("Run error = %v", err)
	}
	waitFor(t, "the job to finish", func() bool { return ws.read("fakerun.state") == "id="+idOf(ws)+"\nphase=done\n" })
	waitFor(t, "the wrapper to end", func() bool { return !execx.Alive(loadState(t, run).Job.Job) })

	// Put the deadline after the job's end: the job then ended in time.
	state := loadState(t, run)
	state.Job.StartedAt = time.Now()
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
	outcome, err := ws.engineOn(run, sheet).Resume(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Status != rundir.StatusDone {
		t.Errorf("outcome = %+v, want the job judged on its merits", outcome)
	}
	if countType(eventTypes(t, run), rundir.EventTimeoutOverruled) != 1 {
		t.Errorf("events = %v, want one timeout_overruled", eventTypes(t, run))
	}
}
