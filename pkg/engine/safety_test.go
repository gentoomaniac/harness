package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

// bigLog is a file larger than the 8 MiB the engine keeps in memory, with a failure marker at
// its start, where only a check of the whole file can see it.
func (w *workspace) bigLog() {
	w.t.Helper()
	line := strings.Repeat("filler ", 1000) + "\n"
	w.write("big.txt", "FAIL early\n"+strings.Repeat(line, 1300)+"OK last\n")
}

func TestCommandExpectSeesTheWholeLogNotOnlyTheTail(t *testing.T) {
	ws := newWorkspace(t)
	ws.bigLog()
	engine, _ := ws.engine(`
name: big
steps:
  - id: big
    kind: command
    command: cat big.txt
    expect: {last_line: '^OK last$', not_contains: '^FAIL early'}
`)
	if outcome := mustRun(t, engine); outcome.Reason != "expect_failed" {
		t.Fatalf("outcome = %+v: a forbidden line before the tail passed", outcome)
	}
}

func TestExpectFilesGoThroughPathguard(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("secret/key.txt", "token\n")
	for _, path := range []string{"secret/key.txt", "../outside.txt"} {
		engine, _ := ws.engine("name: files\nsteps:\n  - id: s\n    kind: command\n    command: echo hi\n    expect: {files: [{path: " + path + ", contains: token}]}\n")
		outcome := mustRun(t, engine)
		if outcome.Reason != "expect_failed" {
			t.Fatalf("%s: outcome = %+v", path, outcome)
		}
		if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "file "+path) {
			t.Errorf("%s: incident does not say which path:\n%s", path, incident)
		}
	}
}

// A status that cannot be read says nothing: not an empty baseline before the start, not a
// verdict after it.
func TestResumeUsesTheStoredVariablesAndRefusesOthers(t *testing.T) {
	ws := newWorkspace(t)
	sheet := `
name: vars
vars: {who: sheet}
steps:
  - id: first
    kind: command
    command: echo one
  - id: second
    kind: command
    command: cat later.txt
    expect: {contains: 'ready flag'}
`
	flag := func(o *Options) { o.Vars = map[string]string{"who": "flag"} }
	engine, run := ws.engine(sheet, flag)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusStopped {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := loadState(t, run).Vars["who"]; got != "flag" {
		t.Fatalf("stored vars = %v", loadState(t, run).Vars)
	}
	ws.write("later.txt", "ready flag\n")

	other := func(o *Options) { o.Vars = map[string]string{"who": "other"} }
	_, err := ws.engineOn(run, sheet, other).Resume(context.Background())
	if err == nil || !strings.Contains(err.Error(), "--var") {
		t.Errorf("Resume with other vars: err = %v", err)
	}
	if outcome, err := ws.engineOn(run, sheet).Resume(context.Background()); err != nil || outcome.Status != rundir.StatusDone {
		t.Errorf("Resume without --var = %+v, %v", outcome, err)
	}
}

func TestResumeRefusesAChangedConfig(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"ls"})
	_, err := ws.engineOn(run, twoSteps).Resume(context.Background())
	if err == nil || !strings.Contains(err.Error(), "config changed") {
		t.Errorf("err = %v", err)
	}
}

func rewriteState(t *testing.T, run *rundir.Run, change func(*rundir.State)) {
	t.Helper()
	state := loadState(t, run)
	change(state)
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
}

// All steps passed and the crash came before run_end: the resume must end the run as done
// without running anything again.
func TestResumeAtTheStartRunsEverything(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	rewriteState(t, run, func(s *rundir.State) {
		s.Status, s.EndedAt = rundir.StatusRunning, nil
		s.Step, s.StepID = 0, "first"
		s.Counters = map[string]rundir.StepCounters{}
	})
	// The first run left its files; a new attempt 1 must not write into them.
	for _, step := range []string{"first", "second"} {
		if err := os.Remove(run.OutputPath(step, 1, ".log")); err != nil {
			t.Fatal(err)
		}
	}
	ws.write("later.txt", "ready\n")
	outcome, err := ws.engineOn(run, twoSteps).Resume(context.Background())
	if err != nil || outcome.Status != rundir.StatusDone {
		t.Fatalf("Resume = %+v, %v", outcome, err)
	}
}

func TestResumeRefusesAnIncoherentCursor(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	rewriteState(t, run, func(s *rundir.State) { s.Step, s.StepID = 1, "first" })
	if _, err := ws.engineOn(run, twoSteps).Resume(context.Background()); err == nil {
		t.Error("an index and an id that disagree were accepted")
	}
}

// The cursor moves in the write that records the step: after the first step, state.json says
// "second" at once.
func TestCursorMovesInOneWrite(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	state := loadState(t, run)
	if state.Step != 1 || state.StepID != "second" {
		t.Errorf("cursor = %d %q", state.Step, state.StepID)
	}
}

// A failing write of the state or the journal stops the run before the next step's command.
func TestFailingJournalWriteStopsBeforeTheNextSideEffect(t *testing.T) {
	for _, file := range []string{"events.jsonl", "state.json"} {
		t.Run(file, func(t *testing.T) {
			ws := newWorkspace(t)
			ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"./break.sh"}, []string{"touch", "*"})
			script := ws.write("break.sh", "#!/bin/sh\nfor d in harness/runs/*; do rm -f \"$d/"+file+"\"; mkdir \"$d/"+file+"\"; done\n")
			if err := os.Chmod(script, 0o755); err != nil {
				t.Fatal(err)
			}
			engine, _ := ws.engine(`
name: journal
steps:
  - id: break
    kind: command
    command: ./break.sh
  - id: side-effect
    kind: command
    command: touch side-effect.txt
`)
			_, err := engine.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), file) {
				t.Fatalf("Run error = %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(ws.root, "side-effect.txt")); statErr == nil {
				t.Error("the next step ran although the journal could not be written")
			}
		})
	}
}

func TestRunWithAnUnwritableJournalStartsNothing(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"touch", "*"})
	engine, run := ws.engine("name: n\nsteps:\n  - id: a\n    kind: command\n    command: touch side-effect.txt\n")
	if err := os.Mkdir(run.Path("events.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Run(context.Background()); err == nil {
		t.Fatal("Run succeeded")
	}
	if _, err := os.Stat(filepath.Join(ws.root, "side-effect.txt")); err == nil {
		t.Error("a command ran although the journal could not be written")
	}
}

func TestKnownFixesAreExpandedOnce(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("flag.txt", "x\n")
	triager := &fakeTriager{decisions: []TriageDecision{{Decision: DecisionFix, FixID: "show"}}}
	engine, run := ws.engine(`
name: fix
steps:
  - id: check
    kind: command
    command: cat flag.txt
    expect: {contains: 'never'}
    on_fail: escalate
    known_fixes:
      show:
        - kind: command
          command: echo '$${literal}'
`, func(o *Options) { o.Triage = triager })
	outcome := mustRun(t, engine)
	// The fix ran (its log exists) and the step was retried; the retry fails the same way.
	if got := strings.TrimSpace(readFile(t, run.OutputPath("check-fix-show-1", 1, ".log"))); got != "${literal}" {
		t.Errorf("fix output = %q, want the text once expanded: ${literal} (outcome %+v)", got, outcome)
	}
}

func TestRunRefusesAStartedRunOnlyAfterTakingTheLock(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	holder, err := rundir.Open(ws.root, ws.cfg.Workspace.Deny, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Lock(); err != nil {
		t.Fatal(err)
	}
	defer holder.Unlock()
	_, err = ws.engineOn(run, twoSteps).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "locked by another harness process") {
		t.Errorf("err = %v: the state was looked at before the lock was held", err)
	}
}

func TestResumeRepairsATornJournalLine(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(twoSteps)
	mustRun(t, engine)
	torn := `{"type":"step_st`
	file, err := os.OpenFile(run.Path("events.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(torn); err != nil {
		t.Fatal(err)
	}
	file.Close()
	ws.write("later.txt", "ready\n")

	if outcome, err := ws.engineOn(run, twoSteps).Resume(context.Background()); err != nil || outcome.Status != rundir.StatusDone {
		t.Fatalf("Resume = %+v, %v", outcome, err)
	}
	events, err := run.ReadEvents()
	if err != nil {
		t.Fatalf("the journal has an unparsable line: %v", err)
	}
	repaired := 0
	for _, event := range events {
		if event["type"] == "journal_repaired" && event["dropped_bytes"] == float64(len(torn)) {
			repaired++
		}
	}
	if repaired != 1 {
		t.Errorf("journal_repaired events = %d", repaired)
	}
	content := readFile(t, run.Path("events.jsonl"))
	for _, line := range strings.Split(strings.TrimSpace(content), "\n") {
		if !json.Valid([]byte(line)) {
			t.Errorf("invalid line in events.jsonl: %q", line)
		}
	}
}

// Names that reach the run folder are checked once more where the path is made.
func TestArtifactPathsStayInTheRunFolder(t *testing.T) {
	ws := newWorkspace(t)
	engine, _ := ws.engine("name: n\nsteps:\n  - id: a\n    kind: command\n    command: echo hi\n")
	engine.opts.Sheet.Steps[0].ID = "../../escape"
	_, err := engine.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not a file in the run folder") {
		t.Errorf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(ws.root, "harness", "escape.log")); statErr == nil {
		t.Error("a log was written outside the run folder")
	}
}
