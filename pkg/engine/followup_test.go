package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

const nextSheet = "name: next\nsteps:\n  - id: again\n    kind: command\n    command: echo again\n"

// followupRecorder is a StartFollowup that remembers what it was asked and can fail.
type followupRecorder struct {
	started []Followup
	err     error
}

func (r *followupRecorder) start(_ context.Context, followup Followup) error {
	if r.err != nil {
		return r.err
	}
	r.started = append(r.started, followup)
	return nil
}

func thenWorkspace(t *testing.T) *workspace {
	t.Helper()
	ws := fooRepo(t)
	ws.write("next.yaml", nextSheet)
	return ws
}

func TestApplyFixesThenStartsTheFollowUpRunOnceAndLinksIt(t *testing.T) {
	ws := thenWorkspace(t)
	recorder := &followupRecorder{}
	engine, run := ws.engine(applyFixesSheet(fooSheetExtra+"    then: next.yaml\n"), func(o *Options) { o.StartFollowup = recorder.start })
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone || len(recorder.started) != 1 {
		t.Fatalf("outcome = %+v, follow-ups %d", outcome, len(recorder.started))
	}
	started := recorder.started[0]
	if started.Sheet != filepath.Join(ws.root, "next.yaml") || started.Parent != run.ID || started.Run.ID == run.ID {
		t.Errorf("follow-up = %+v", started)
	}
	if outcome.Followup != started.Run.ID || loadState(t, run).Followup != started.Run.ID {
		t.Errorf("outcome follow-up %q, state %q, want %q", outcome.Followup, loadState(t, run).Followup, started.Run.ID)
	}
	if ws.git("rev-list", "--count", "HEAD") != "2" || ws.read("a.txt") != "foo bar\n" {
		t.Error("the fix must be committed before the follow-up starts")
	}
}

// The follow-up is a run of its own: it names its parent and keeps the judge rounds counted so far.
func TestFollowUpRunNamesItsParentAndCarriesTheJudgeRounds(t *testing.T) {
	ws := judgeWorkspace(t, "stop")
	parentEngine, parent := ws.engine(judgeSheet)
	mustRun(t, parentEngine)
	ws.submit(parent, false, pageFixes)

	child, err := rundir.Create(ws.root, ws.cfg.Workspace.Deny)
	if err != nil {
		t.Fatal(err)
	}
	next := nextSheet
	sheet, err := runsheet.Parse([]byte(next), nil)
	if err != nil {
		t.Fatal(err)
	}
	childEngine, err := New(Options{Config: ws.cfg, Sheet: sheet, SheetPath: filepath.Join(ws.root, "next.yaml"), Run: child, Parent: parent.ID, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ws.write("next.yaml", next)
	if outcome := mustRun(t, childEngine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if state := loadState(t, child); state.Parent != parent.ID || state.JudgeRound != 1 {
		t.Errorf("child state: parent %q, judge round %d", state.Parent, state.JudgeRound)
	}
}

func TestApplyFixesThenResumesAStartThatFailedWithoutMakingASecondRun(t *testing.T) {
	ws := thenWorkspace(t)
	recorder := &followupRecorder{err: errors.New("cannot start")}
	sheet := applyFixesSheet(fooSheetExtra + "    then: next.yaml\n")
	engine, run := ws.engine(sheet, func(o *Options) { o.StartFollowup = recorder.start })
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusStopped || !strings.Contains(readFile(t, outcome.Incident), "cannot start") {
		t.Fatalf("outcome = %+v", outcome)
	}
	first := loadState(t, run).Followup
	if first == "" {
		t.Fatal("the follow-up id must be saved before the start")
	}

	recorder.err = nil
	resumed, err := ws.engineOn(run, sheet, func(o *Options) { o.StartFollowup = recorder.start }).Resume(context.Background())
	if err != nil || resumed.Status != rundir.StatusDone || resumed.Followup != first {
		t.Fatalf("resumed = %+v, %v", resumed, err)
	}
	if len(recorder.started) != 1 || recorder.started[0].Run.ID != first {
		t.Errorf("started %d follow-ups", len(recorder.started))
	}
	if ws.git("rev-list", "--count", "HEAD") != "2" {
		t.Error("the fix was committed again")
	}
}

func TestApplyFixesThenWithAnUnloadableSheetChangesNothing(t *testing.T) {
	ws := fooRepo(t)
	ws.write("next.yaml", "name: [broken")
	recorder := &followupRecorder{}
	engine, _ := ws.engine(applyFixesSheet(fooSheetExtra+"    then: next.yaml\n"), func(o *Options) { o.StartFollowup = recorder.start })
	outcome := mustRun(t, engine)
	if outcome.Reason != "refused" || ws.read("a.txt") != "foo\n" || len(recorder.started) != 0 {
		t.Errorf("outcome = %+v, a.txt = %q", outcome, ws.read("a.txt"))
	}
}

func TestThenNeedsAWayToStartTheFollowUp(t *testing.T) {
	ws := fooRepo(t)
	sheet, err := runsheet.Parse([]byte(applyFixesSheet("    then: next.yaml\n")), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Config: ws.cfg, Sheet: sheet}); err == nil || !strings.Contains(err.Error(), "`then`") {
		t.Errorf("New() error = %v", err)
	}
}

// judgeThenSheet is the judge sheet with a follow-up run after its apply_fixes step, which takes
// the fix list of the verdict (no `fixes:`), so the run's pending fixes are what it applies.
var judgeThenSheet = strings.Replace(judgeSheet, "  - id: after\n    kind: command\n    command: echo after\n", "", 1) + "    then: next.yaml\n"

// A crash at any point between the commit and the start of the follow-up must not lose the
// follow-up: the resume finishes the committed transaction before it asks whether any fixes are
// pending, and starts the follow-up once, with the id saved in the parent.
func TestApplyFixesFollowUpSurvivesACrashAtEveryPoint(t *testing.T) {
	for _, stage := range []string{"committed", "followup recorded", "followup started"} {
		t.Run(stage, func(t *testing.T) {
			ws := judgeWorkspace(t, "stop")
			ws.write("next.yaml", nextSheet)
			engine, run := ws.engine(judgeThenSheet, func(o *Options) { o.StartFollowup = (&followupRecorder{}).start })
			mustRun(t, engine)
			ws.submit(run, false, pageFixes)
			before := ws.head()

			crashing := ws.engineOn(run, judgeThenSheet, func(o *Options) { o.StartFollowup = (&followupRecorder{}).start })
			crashing.hooks.afterFixStage = func(got string) error {
				if got == stage {
					return errCrash
				}
				return nil
			}
			if _, err := crashing.Resume(context.Background()); !errors.Is(err, errCrash) {
				t.Fatalf("no crash at %q: %v", stage, err)
			}

			recorder := &followupRecorder{}
			outcome, err := ws.engineOn(run, judgeThenSheet, func(o *Options) { o.StartFollowup = recorder.start }).Resume(context.Background())
			if err != nil || outcome.Status != rundir.StatusDone {
				t.Fatalf("outcome = %+v, %v", outcome, err)
			}
			state := loadState(t, run)
			if len(recorder.started) != 1 || state.Followup == "" || recorder.started[0].Run.ID != state.Followup || outcome.Followup != state.Followup {
				t.Errorf("follow-ups started by the resume: %d, state %q, outcome %q", len(recorder.started), state.Followup, outcome.Followup)
			}
			if state.PendingFixes != "" || ws.git("rev-list", "--count", before+"..HEAD") != "1" {
				t.Errorf("pending %q, %s commits", state.PendingFixes, ws.git("rev-list", "--count", before+"..HEAD"))
			}
		})
	}
}

// The follow-up run takes the workspace while this run has let go of it. When it fails to start
// and another run got the workspace in that gap, the error says so.
func TestFollowUpThatFailsToStartNamesALockTakenInTheGap(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.write("a.txt", "foo\n")
	ws.write("fixes.json", fixList("foo", "foo bar"))
	ws.write("next.yaml", nextSheet)
	ws.git("add", "a.txt")
	ws.git("commit", "-q", "-m", "foo")
	takeover := func(context.Context, Followup) error {
		lock, err := rundir.LockWorkspace(ws.root, 0)
		if err != nil {
			t.Error(err)
		}
		t.Cleanup(lock.Unlock)
		return errors.New("no capacity")
	}
	engine, _ := ws.boxed(applyFixesSheet(fooSheetExtra+"    then: next.yaml\n"), func(o *Options) { o.StartFollowup = takeover })
	if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "another run took the workspace in the gap") || !strings.Contains(err.Error(), "no capacity") {
		t.Errorf("Run = %v", err)
	}
}
