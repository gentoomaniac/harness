package engine

import (
	"strings"
	"testing"

	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

// A step that fails on its first run and passes once ./fixed exists.
const triageSheet = `
name: triage
steps:
  - id: check
    title: Check
    kind: command
    command: cat fixed
    expect: {contains: '^ok$'}
    on_fail: %s
    retries: %d
    known_fixes:
      make-ok:
        - kind: edit
          file: fixed
          old: broken
          new: ok
`

func triageEngine(t *testing.T, onFail string, retries int, decisions ...TriageDecision) (*Engine, *rundir.Run, *fakeTriager, *workspace) {
	t.Helper()
	ws := newWorkspace(t)
	ws.write("fixed", "broken\n")
	triager := &fakeTriager{decisions: decisions}
	sheet := strings.Replace(strings.Replace(triageSheet, "%s", onFail, 1), "%d", string(rune('0'+retries)), 1)
	engine, run := ws.engine(sheet, func(o *Options) { o.Triage = triager })
	return engine, run, triager, ws
}

func TestTriageRetryRunsTheStepAgain(t *testing.T) {
	ws := newWorkspace(t)
	ws.addFlakyScript()
	triager := &fakeTriager{decisions: []TriageDecision{{Decision: DecisionRetry, Notes: "flaky"}}}
	engine, run := ws.engine(`
name: retry
steps:
  - id: flaky
    kind: command
    command: ./flaky.sh
    on_fail: escalate
    retries: 1
`, func(o *Options) { o.Triage = triager })
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone || triager.calls() != 1 {
		t.Fatalf("outcome = %+v, calls = %d", outcome, triager.calls())
	}
	if counters := loadState(t, run).Counters["flaky"]; counters.Retries != 1 || counters.TriageCalls != 1 {
		t.Errorf("counters = %+v", counters)
	}
}

func TestTriageDecisions(t *testing.T) {
	tests := []struct {
		name       string
		onFail     string
		retries    int
		decision   TriageDecision
		wantStatus rundir.Status
		wantCalls  int
		wantNote   string
	}{
		{"retry with retries left", "escalate", 1, TriageDecision{Decision: DecisionRetry}, rundir.StatusEscalated, 1, ""},
		{"retry without retries", "escalate", 0, TriageDecision{Decision: DecisionRetry, Notes: "try again"}, rundir.StatusEscalated, 1, "no retries left"},
		{"escalate", "escalate", 0, TriageDecision{Decision: DecisionEscalate, Notes: "cannot tell"}, rundir.StatusEscalated, 1, "cannot tell"},
		{"done counts as escalate", "escalate", 0, TriageDecision{Decision: DecisionDone, Notes: "looks fine to me"}, rundir.StatusEscalated, 1, "looks fine to me"},
		{"unknown fix", "escalate", 0, TriageDecision{Decision: DecisionFix, FixID: "nope"}, rundir.StatusEscalated, 1, `unknown fix "nope"`},
		{"escalate under stop stops", "stop", 0, TriageDecision{Decision: DecisionEscalate}, rundir.StatusStopped, 1, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine, _, triager, _ := triageEngine(t, tt.onFail, tt.retries, tt.decision)
			outcome := mustRun(t, engine)
			if outcome.Status != tt.wantStatus || triager.calls() != tt.wantCalls {
				t.Fatalf("outcome = %+v, triage calls = %d", outcome, triager.calls())
			}
			if tt.wantNote != "" {
				if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "## Triage notes") || !strings.Contains(incident, tt.wantNote) {
					t.Errorf("incident:\n%s", incident)
				}
			}
		})
	}
}

func TestTriageSeesTheCappedFailure(t *testing.T) {
	engine, _, triager, _ := triageEngine(t, "escalate", 0)
	mustRun(t, engine)
	input := triager.inputs[0]
	if input.Step.ID != "check" || input.Attempt != 1 || input.Command != "cat fixed" || input.LastLine != "broken" ||
		input.Reason != "expect_failed" || !strings.Contains(input.Output, "broken") || len(input.Failures) == 0 {
		t.Errorf("input = %+v", input)
	}
}

func TestTriageFixAppliesTheKnownFixAndRetries(t *testing.T) {
	engine, run, triager, ws := triageEngine(t, "escalate", 0, TriageDecision{Decision: DecisionFix, FixID: "make-ok"})
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone || triager.calls() != 1 {
		t.Fatalf("outcome = %+v, calls = %d", outcome, triager.calls())
	}
	if got := ws.read("fixed"); got != "ok\n" {
		t.Errorf("fixed = %q", got)
	}
	counters := loadState(t, run).Counters["check"]
	if counters.Attempts != 2 || counters.Retries != 1 || counters.TriageCalls != 1 {
		t.Errorf("counters = %+v", counters)
	}
}

func TestTriageLimitSendsTheNextFailureStraightToOnFail(t *testing.T) {
	// The fix applies, but the file is made broken again by the retried step's command being
	// the same: after the first triage call the limit (1) is used up.
	ws := newWorkspace(t)
	triager := &fakeTriager{decisions: []TriageDecision{{Decision: DecisionRetry}, {Decision: DecisionRetry}}}
	engine, run := ws.engine(`
name: limit
steps:
  - id: bad
    kind: command
    command: "false"
    on_fail: escalate
    retries: 5
`, func(o *Options) { o.Triage = triager })
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
	if triager.calls() != 1 {
		t.Errorf("triage calls = %d, want 1 (limits.triage)", triager.calls())
	}
	if counters := loadState(t, run).Counters["bad"]; counters.Attempts != 2 || counters.TriageCalls != 1 {
		t.Errorf("counters = %+v", counters)
	}
}

func TestNilTriagerGoesStraightToOnFail(t *testing.T) {
	ws := newWorkspace(t)
	engine, _ := ws.engine(`
name: none
steps:
  - id: bad
    kind: command
    command: "false"
    on_fail: escalate
`)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
}
