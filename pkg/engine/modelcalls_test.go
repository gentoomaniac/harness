package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// A step that fails until ./fixed holds "ok", with a known fix that makes it so.
const modelSheet = `
name: model
steps:
  - id: setup
    kind: command
    command: echo setup done
  - id: check
    title: Check the state
    kind: command
    command: cat fixed
    expect: {contains: '^ok$'}
    on_fail: escalate
    retries: 1
    known_fixes:
      make-ok:
        - kind: edit
          file: fixed
          old: broken
          new: ok
`

func finish(decision, extra string) model.Response {
	return model.ToolResponse("finish_step", fmt.Sprintf(`{"step_id":"check","decision":%q,"result_line":"seen it"%s}`, decision, extra))
}

// modelEngine is an engine whose model is a replay of the given responses.
func modelEngine(t *testing.T, sheet string, responses ...model.Response) (*Engine, *rundir.Run, *model.Replay, *workspace) {
	t.Helper()
	ws := newWorkspace(t)
	ws.write("fixed", "broken\n")
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	replay := model.NewReplay(responses...)
	engine, run := ws.engine(sheet, func(o *Options) { o.Model = replay })
	return engine, run, replay, ws
}

func TestModelTriageFixAppliesTheKnownFix(t *testing.T) {
	engine, run, replay, ws := modelEngine(t, modelSheet, finish("fix", `,"fix_id":"make-ok"`))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone || ws.read("fixed") != "ok\n" {
		t.Fatalf("outcome = %+v, fixed = %q", outcome, ws.read("fixed"))
	}
	if counters := loadState(t, run).Counters["check"]; counters.TriageCalls != 1 || counters.Retries != 1 {
		t.Errorf("counters = %+v", counters)
	}

	request := replay.Requests()[0]
	user := request.Messages[1].Content
	for _, want := range []string{
		"Step check: Check the state", "This is the first failure; no retry has run yet.", "Retries used: 0 of 1 (1 left). The step's on_fail is escalate.",
		"Failure type: expect_failed (the command ran, but its result did not match", "What ran: cat fixed", "Last line of its output: broken",
		`- make-ok: edit fixed, replace "broken" with "ok"`, "- retry when", "- fix when", "- escalate when",
		"Result line of the step before: setup done", "Output:\nbroken",
	} {
		if !strings.Contains(user, want) {
			t.Errorf("the model was not told %q:\n%s", want, user)
		}
	}
	if got := strings.Join(eventTypes(t, run), " "); !strings.Contains(got, "model_call model_result triage") {
		t.Errorf("events = %s", got)
	}
	if record := readFile(t, run.Path("model", "check-1.json")); !strings.Contains(record, `"role": "triage"`) || !strings.Contains(record, `"fix_id": "make-ok"`) {
		t.Errorf("record:\n%s", record)
	}
}

func TestModelTriageRetry(t *testing.T) {
	ws := newWorkspace(t)
	ws.addFlakyScript()
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	replay := model.NewReplay(model.ToolResponse("finish_step", `{"step_id":"flaky","decision":"retry","result_line":"transient"}`))
	engine, _ := ws.engine(`
name: retry
steps:
  - id: flaky
    kind: command
    command: ./flaky.sh
    on_fail: escalate
    retries: 1
`, func(o *Options) { o.Model = replay })
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestModelTriageEscalate(t *testing.T) {
	engine, _, _, _ := modelEngine(t, modelSheet, finish("escalate", `,"notes":"cannot tell"`))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "seen it\ncannot tell") {
		t.Errorf("incident:\n%s", incident)
	}
}

// Triage is offered retry, fix and escalate: `done` is not an answer to "what next?".
func TestTriageOffersItsOwnDecisions(t *testing.T) {
	engine, _, replay, _ := modelEngine(t, modelSheet, finish("done", ""), finish("escalate", ""))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
	requests := replay.Requests()
	if enum := string(requests[0].Tools[0].Parameters); !strings.Contains(enum, `"enum":["retry","fix","escalate"]`) {
		t.Errorf("finish_step = %s", enum)
	}
	nudge := requests[1].Messages[len(requests[1].Messages)-1].Content
	if !strings.Contains(nudge, "decision must be one of retry, fix, escalate") {
		t.Errorf("the model was told %q", nudge)
	}
}

func TestTriageWithoutKnownFixesDoesNotOfferFix(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	replay := model.NewReplay(model.ToolResponse("finish_step", `{"step_id":"c","decision":"escalate","result_line":"x"}`))
	engine, _ := ws.engine("name: n\nsteps:\n  - {id: c, kind: command, command: 'false', on_fail: escalate}\n", func(o *Options) { o.Model = replay })
	mustRun(t, engine)
	request := replay.Requests()[0]
	user := request.Messages[1].Content
	if enum := string(request.Tools[0].Parameters); !strings.Contains(enum, `"enum":["retry","escalate"]`) || strings.Contains(user, "Known fixes") || strings.Contains(user, "- fix when") {
		t.Errorf("fix was offered:\n%s\n%s", enum, user)
	}
	if !strings.Contains(user, "retry is not possible: the step has no retries left") {
		t.Errorf("the model was not told that no retry is left:\n%s", user)
	}
}

func TestTriageTaskSaysWhatWasTried(t *testing.T) {
	step := runsheet.Step{ID: "s", OnFail: runsheet.OnFailStop, Retries: 2}
	task := triageTask(TriageInput{Step: step, Attempt: 2, Reason: ReasonTimeout, RetriesLeft: 1})
	for _, want := range []string{"This is attempt 2.", "Retries used: 1 of 2 (1 left). The step's on_fail is stop.", "Failure type: timeout (the step took longer than its timeout)."} {
		if !strings.Contains(task, want) {
			t.Errorf("task lacks %q:\n%s", want, task)
		}
	}
	if strings.Contains(task, "first failure") {
		t.Errorf("a second attempt is called the first failure:\n%s", task)
	}
}

// What commands print is untrusted: the triage prompt takes a few short lines of it.
func TestTriageTaskCapsWhatCommandsPrint(t *testing.T) {
	huge := strings.Repeat("x\ny\x1b[31m ", 100_000)
	input := TriageInput{
		Step: runsheet.Step{ID: "s"}, Attempt: 1, Reason: ReasonExpectFailed, Command: huge, LastLine: huge,
		Failures: []string{huge, huge, huge, huge, huge, huge, huge},
	}
	task := triageTask(input)
	if len(task) > 3000 || strings.ContainsRune(task, 0x1b) {
		t.Errorf("the task has %d bytes", len(task))
	}
	for _, line := range strings.Split(task, "\n") {
		if len(line) > maxPromptLineRunes+40 {
			t.Errorf("a line has %d bytes: %.60q", len(line), line)
		}
	}
	if !strings.Contains(task, "Failed check: and 2 more") {
		t.Errorf("the extra failures are not counted:\n%s", task)
	}
}

// AT 4: the model only answers with text; it is nudged twice, then the step escalates.
func TestAnEarlyStoppingModelIsNudgedTwiceThenTheStepEscalates(t *testing.T) {
	engine, run, replay, _ := modelEngine(t, modelSheet,
		model.TextResponse("I will continue in the next reply."), model.TextResponse("Still thinking."), model.TextResponse("Later."))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "expect_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(replay.Requests()) != 3 {
		t.Errorf("%d requests, want 3 (the call and two nudges)", len(replay.Requests()))
	}
	types := eventTypes(t, run)
	if countType(types, "nudge") != 2 || countType(types, "model_result") != 1 {
		t.Errorf("events = %v", types)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "no valid finish_step after 2 nudges") {
		t.Errorf("incident:\n%s", incident)
	}
}

func TestAnInvalidFinishStepIsANudge(t *testing.T) {
	engine, run, _, _ := modelEngine(t, modelSheet,
		model.ToolResponse("finish_step", `{"step_id":"check","decision":"fix","result_line":"x","fix_id":"nope"}`),
		finish("fix", `,"fix_id":"make-ok"`))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if countType(eventTypes(t, run), "nudge") != 1 {
		t.Error("the invalid finish_step was not nudged")
	}
}

func TestAModelThatIsNotThereEscalatesWithTheReason(t *testing.T) {
	engine, _, _, _ := modelEngine(t, modelSheet) // the replay has no answer
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "triage failed:") || !strings.Contains(incident, "no more responses") {
		t.Errorf("incident:\n%s", incident)
	}
}

// AT 6: a 400-line output reaches the model as at most 40 lines.
func TestALongOutputReachesTheModelCapped(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("long.txt", strings.Repeat("a line of output\n", 399)+"the end\n")
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	replay := model.NewReplay(model.ToolResponse("finish_step", `{"step_id":"long","decision":"escalate","result_line":"x"}`))
	engine, _ := ws.engine(`
name: long
steps:
  - id: long
    kind: command
    command: cat long.txt
    expect: {contains: 'never there'}
    on_fail: escalate
`, func(o *Options) { o.Model = replay })
	mustRun(t, engine)

	user := replay.Requests()[0].Messages[1].Content
	_, output, _ := strings.Cut(user, "Output:\n")
	output, _, _ = strings.Cut(output, "\nEnd by calling")
	lines := strings.Split(strings.TrimSpace(output), "\n")
	// The cut marker comes on top of the 40 lines.
	if len(lines) != 41 || !strings.HasPrefix(lines[0], "[cut 360 lines") || lines[40] != "the end" {
		t.Errorf("the model got %d lines, first %q, last %q", len(lines), lines[0], lines[len(lines)-1])
	}
}

func TestOptionsTriageOverridesTheModel(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("fixed", "broken\n")
	triager := &fakeTriager{decisions: []TriageDecision{{Decision: DecisionEscalate}}}
	replay := model.NewReplay()
	engine, _ := ws.engine(modelSheet, func(o *Options) { o.Model, o.Triage = replay, triager })
	mustRun(t, engine)
	if triager.calls() != 1 || len(replay.Requests()) != 0 {
		t.Errorf("fake triager calls = %d, model requests = %d", triager.calls(), len(replay.Requests()))
	}
}
