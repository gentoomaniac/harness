package engine

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

func TestCommandStepsRunToDone(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(`
name: simple
steps:
  - id: hello
    kind: command
    command: echo hello world
    expect: {last_line: '^hello world$'}
  - id: again
    kind: command
    command: "true"
`)
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone || outcome.ExitCode() != 0 {
		t.Fatalf("outcome = %+v", outcome)
	}
	state := loadState(t, run)
	if state.Status != rundir.StatusDone || state.Step != 2 || state.EndedAt == nil || state.Version != "test" || state.SheetHash == "" {
		t.Errorf("state = %+v", state)
	}
	if log := readFile(t, run.OutputPath("hello", 1, ".log")); log != "hello world\n" {
		t.Errorf("log = %q", log)
	}
	want := []string{"run_start", "step_start", "command", "command_end", "expect", "step_end", "step_start", "command", "command_end", "expect", "step_end", "run_end"}
	if got := eventTypes(t, run); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("events = %v", got)
	}
}

func TestFailedStepEndsAccordingToOnFail(t *testing.T) {
	tests := []struct {
		onFail     string
		wantStatus rundir.Status
		wantCode   int
		escalation int
	}{
		{"stop", rundir.StatusStopped, 2, 0},
		{"escalate", rundir.StatusEscalated, 3, 1},
	}
	for _, tt := range tests {
		t.Run(tt.onFail, func(t *testing.T) {
			ws := newWorkspace(t)
			engine, run := ws.engine(`
name: failing
steps:
  - id: bad
    title: Bad step
    kind: command
    command: echo nope
    expect: {contains: 'yes'}
    on_fail: ` + tt.onFail + `
  - id: never
    kind: command
    command: "true"
`)
			outcome := mustRun(t, engine)
			if outcome.Status != tt.wantStatus || outcome.ExitCode() != tt.wantCode || outcome.Reason != "expect_failed" {
				t.Fatalf("outcome = %+v", outcome)
			}
			state := loadState(t, run)
			if state.Status != tt.wantStatus || state.Step != 0 {
				t.Errorf("state = %+v", state)
			}
			types := eventTypes(t, run)
			if countType(types, "escalation") != tt.escalation || types[len(types)-1] != "run_end" || countType(types, "step_start") != 1 {
				t.Errorf("events = %v", types)
			}
			incident := readFile(t, outcome.Incident)
			for _, want := range []string{"# Incident: bad: Bad step", "reason: expect_failed", "attempt: 1", "echo nope", "output does not contain", "nope", run.OutputPath("bad", 1, ".log")} {
				if !strings.Contains(incident, want) {
					t.Errorf("incident lacks %q:\n%s", want, incident)
				}
			}
			if filepath.Base(outcome.Incident) != "01-bad.md" {
				t.Errorf("incident path = %s", outcome.Incident)
			}
		})
	}
}

func TestIncidentCapsTheOutput(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Limits.OutputLines = 5
	ws.write("big.txt", "1\n2\n3\n4\n5\n6\n7\n8\n")
	engine, _ := ws.engine(`
name: big
steps:
  - id: big
    kind: command
    command: cat big.txt
    expect: {exit_code: 1}
`)
	incident := readFile(t, mustRun(t, engine).Incident)
	if !strings.Contains(incident, "[cut 3 lines") || strings.Contains(incident, "\n2\n") || !strings.Contains(incident, "\n6\n") {
		t.Errorf("incident:\n%s", incident)
	}
}

func TestRetriesCountAttempts(t *testing.T) {
	ws := newWorkspace(t)
	ws.addFlakyScript()
	engine, run := ws.engine(`
name: retry
steps:
  - id: flaky
    kind: command
    command: ./flaky.sh
    on_fail: retry
    retries: 2
`)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	counters := loadState(t, run).Counters["flaky"]
	if counters.Attempts != 2 || counters.Retries != 1 {
		t.Errorf("counters = %+v", counters)
	}
	if readFile(t, run.OutputPath("flaky", 1, ".log")) != "first\n" || readFile(t, run.OutputPath("flaky", 2, ".log")) != "ok\n" {
		t.Error("each attempt has its own log")
	}
	if got := countType(eventTypes(t, run), "retry"); got != 1 {
		t.Errorf("retry events = %d", got)
	}
}

func TestRetriesRunOutThenEscalate(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(`
name: retry
steps:
  - id: bad
    kind: command
    command: "false"
    on_fail: retry
    retries: 2
`)
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
	if counters := loadState(t, run).Counters["bad"]; counters.Attempts != 3 || counters.Retries != 2 {
		t.Errorf("counters = %+v", counters)
	}
}

func TestPolicyRefusalIsAStepFailure(t *testing.T) {
	ws := newWorkspace(t)
	engine, _ := ws.engine(`
name: refused
steps:
  - id: rm
    kind: command
    command: rm -rf data
  - id: unlisted
    kind: command
    command: ls
`)
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusStopped || outcome.Reason != "refused" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "always denied") {
		t.Errorf("incident:\n%s", incident)
	}
}

func TestCommandTimeout(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"sleep", "*"})
	engine, _ := ws.engine(`
name: slow
steps:
  - id: slow
    kind: command
    command: sleep 30
    timeout: 100ms
`)
	if outcome := mustRun(t, engine); outcome.Reason != "timeout" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestCaptureFeedsLaterSteps(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(`
name: capture
steps:
  - id: first
    kind: command
    command: echo build=abc-123
    capture: {build: '^build=(\S+)$'}
  - id: second
    kind: command
    command: echo got ${build}
    expect: {last_line: '^got abc-123$'}
`)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := loadState(t, run).Captured["build"]; got != "abc-123" {
		t.Errorf("captured = %q", got)
	}
}

func TestCaptureWithoutMatchFailsTheStep(t *testing.T) {
	ws := newWorkspace(t)
	engine, _ := ws.engine(`
name: capture
steps:
  - id: first
    kind: command
    command: echo nothing here
    capture: {build: '^build=(\S+)$'}
`)
	outcome := mustRun(t, engine)
	if outcome.Reason != "capture_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "capture build") {
		t.Errorf("incident:\n%s", incident)
	}
}

func TestEveryFailureReasonIsAKnownFailureType(t *testing.T) {
	for _, reason := range []string{
		ReasonExpectFailed, ReasonStale, ReasonTimeout, ReasonKilled, ReasonRefused,
		ReasonCaptureFailed, ReasonEditFailed, ReasonCommitFailed, ReasonJobFailed, ReasonStatusUnreliable,
	} {
		found := false
		for _, known := range runsheet.FailureTypes {
			found = found || known == reason
		}
		if !found {
			t.Errorf("%s is missing in runsheet.FailureTypes", reason)
		}
	}
}

func TestNewRejectsKindsNotSupportedYet(t *testing.T) {
	ws := newWorkspace(t)
	sheet, err := runsheet.Parse([]byte(`
name: later
steps:
  - id: summary
    kind: report
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(Options{Config: ws.cfg, Sheet: sheet})
	if err == nil || !strings.Contains(err.Error(), "kind report is not supported yet") {
		t.Errorf("err = %v", err)
	}
}

func TestVarsOptionOverridesTheSheet(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(`
name: vars
vars: {who: sheet}
steps:
  - id: say
    kind: command
    command: echo ${who}
`, func(o *Options) { o.Vars = map[string]string{"who": "flag"} })
	mustRun(t, engine)
	if got := readFile(t, run.OutputPath("say", 1, ".log")); got != "flag\n" {
		t.Errorf("log = %q", got)
	}
}

func TestPlanExpandsVarsAndShowsCaptures(t *testing.T) {
	ws := newWorkspace(t)
	engine, _ := ws.engine(`
name: plan
vars: {who: you}
steps:
  - id: a
    kind: command
    command: echo hi ${who}
    capture: {tok: '(\d+)'}
  - id: b
    kind: command
    command: echo ${tok}
  - id: c
    kind: command
    command: rm x
  - id: e
    kind: edit
    file: f.txt
    old: one
    new: two
  - id: m
    kind: commit
    files: [f.txt]
    message: msg
`)
	plan, err := engine.Plan()
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 5 || plan[0].Actions[0] != "echo hi you" || plan[1].Actions[0] != "echo ${tok}" {
		t.Fatalf("plan = %+v", plan)
	}
	if !strings.Contains(plan[2].Refused, "always denied") || plan[0].Refused != "" {
		t.Errorf("refusals: %+v", plan)
	}
	if !strings.Contains(plan[3].Actions[0], "edit f.txt") || !strings.Contains(plan[4].Actions[1], "git commit") {
		t.Errorf("plan = %+v", plan)
	}
}

func TestTheRunLockIsHeldWhileRunning(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine(`
name: locked
steps:
  - id: a
    kind: command
    command: echo hi
`)
	other, err := rundir.Open(ws.root, ws.cfg.Workspace.Deny, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Lock(); err != nil {
		t.Fatal(err)
	}
	_, err = engine.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "is locked by another harness process") {
		t.Errorf("err = %v", err)
	}
}

func TestCallerVarsAreQuotedInRegexesAlsoAfterAResume(t *testing.T) {
	ws := newWorkspace(t)
	sheet := `
name: caller
vars: {who: sheet}
steps:
  - id: read
    kind: command
    command: cat later.txt
    expect: {last_line: '^${who}$'}
`
	ws.write("later.txt", "axb\n")
	caller := func(o *Options) {
		o.Vars, o.LiteralVars = map[string]string{"who": "a.b"}, []string{"who"}
	}
	engine, run := ws.engine(sheet, caller)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusStopped {
		t.Fatalf("a caller's a.b matched axb as a regex: %+v", outcome)
	}
	if got := loadState(t, run).LiteralVars; len(got) != 1 || got[0] != "who" {
		t.Fatalf("stored literal vars = %v", got)
	}
	if outcome, err := ws.engineOn(run, sheet).Resume(context.Background()); err != nil || outcome.Status != rundir.StatusStopped {
		t.Fatalf("resume lost the quoting: %+v, %v", outcome, err)
	}
	ws.write("later.txt", "a.b\n")
	if outcome, err := ws.engineOn(run, sheet).Resume(context.Background()); err != nil || outcome.Status != rundir.StatusDone {
		t.Errorf("resume with the literal value = %+v, %v", outcome, err)
	}
}

func TestOwnerVarsStayRegexes(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("later.txt", "axb\n")
	engine, _ := ws.engine(`
name: owner
vars: {who: sheet}
steps:
  - id: read
    kind: command
    command: cat later.txt
    expect: {last_line: '^${who}$'}
`, func(o *Options) { o.Vars = map[string]string{"who": "a.b"} })
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Errorf("an owner's --var is no regex: %+v", outcome)
	}
}
