package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

const wordsSheet = `
name: words
steps:
  - id: rename
    title: Rename the greeting
    kind: edit_from_words
    instruction: Change the greeting from hello to goodbye.
    anchor: 'greeting = '
    files: [greeting.txt]
    verify:
      command: cat greeting.txt
      expect: {contains: 'goodbye'}
    on_fail: escalate
`

func editCall(arguments string) model.Response { return model.ToolResponse("edit", arguments) }

func doneCall(decision string) model.Response {
	return model.ToolResponse("finish_step", `{"step_id":"rename","decision":"`+decision+`","result_line":"all done","notes":"n"}`)
}

func wordsEngine(t *testing.T, sheet string, responses ...model.Response) (*Engine, *rundir.Run, *model.Replay, *workspace) {
	t.Helper()
	ws := newWorkspace(t)
	ws.write("greeting.txt", "greeting = hello\n")
	ws.write("other.txt", "hello\n")
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	replay := model.NewReplay(responses...)
	engine, run := ws.engine(sheet, func(o *Options) { o.Model = replay })
	return engine, run, replay, ws
}

func TestEditFromWordsPassesWhenVerifyPasses(t *testing.T) {
	engine, run, replay, ws := wordsEngine(t, wordsSheet,
		model.ToolResponse("read_excerpt", `{"file":"greeting.txt"}`),
		editCall(`{"file":"greeting.txt","old":"hello","new":"goodbye"}`),
		doneCall("done"))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone || ws.read("greeting.txt") != "greeting = goodbye\n" {
		t.Fatalf("outcome = %+v, file = %q", outcome, ws.read("greeting.txt"))
	}

	requests := replay.Requests()
	user := requests[0].Messages[1].Content
	for _, want := range []string{"Step rename: Rename the greeting", "Change the greeting from hello to goodbye.", "greeting = ", "only these files: greeting.txt"} {
		if !strings.Contains(user, want) {
			t.Errorf("the model was not told %q:\n%s", want, user)
		}
	}
	var tools []string
	for _, def := range requests[0].Tools {
		tools = append(tools, def.Name)
	}
	if strings.Join(tools, ",") != "edit,read_excerpt,finish_step" {
		t.Errorf("tools = %v", tools)
	}
	if readFile(t, run.Path("model", "rename-1.json")) == "" || countType(eventTypes(t, run), "model_result") != 1 {
		t.Error("the call left no record")
	}
}

func TestEditFromWordsFailsWhenVerifyFailsWhateverTheModelSays(t *testing.T) {
	engine, _, _, ws := wordsEngine(t, wordsSheet,
		editCall(`{"file":"greeting.txt","old":"hello","new":"howdy"}`), doneCall("done"))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != ReasonExpectFailed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if ws.read("greeting.txt") != "greeting = howdy\n" {
		t.Errorf("file = %q", ws.read("greeting.txt"))
	}
}

func TestEditFromWordsOnlyTouchesTheNamedFiles(t *testing.T) {
	engine, _, replay, ws := wordsEngine(t, wordsSheet,
		editCall(`{"file":"other.txt","old":"hello","new":"goodbye"}`), doneCall("done"))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
	if ws.read("other.txt") != "hello\n" {
		t.Errorf("other.txt = %q", ws.read("other.txt"))
	}
	refusal := replay.Requests()[1].Messages[3].Content
	if !strings.Contains(refusal, "other.txt is not one of the files this step names") {
		t.Errorf("the model was told %q", refusal)
	}
}

func TestEditFromWordsFailureTypes(t *testing.T) {
	tests := []struct {
		name      string
		responses []model.Response
		sheet     string
		want      string
	}{
		{"text only answers", []model.Response{model.TextResponse("a"), model.TextResponse("b"), model.TextResponse("c")}, wordsSheet, ReasonNoFinishStep},
		{"invalid finish_step", []model.Response{doneCall("maybe"), doneCall("maybe"), doneCall("maybe")}, wordsSheet, ReasonInvalidAnswer},
		{"the model gives up", []model.Response{doneCall("escalate")}, wordsSheet, ReasonEditFailed},
		{"the model is not there", nil, wordsSheet, ReasonEditFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine, _, _, _ := wordsEngine(t, tt.sheet, tt.responses...)
			if outcome := mustRun(t, engine); outcome.Status != rundir.StatusEscalated || outcome.Reason != tt.want {
				t.Errorf("outcome = %+v, want reason %s", outcome, tt.want)
			}
		})
	}
}

// The model's edit is only believed after a command checked it: a sheet without verify does not load.
func TestEditFromWordsWithoutVerifyIsRefused(t *testing.T) {
	sheet := strings.Replace(wordsSheet, "    verify:\n      command: cat greeting.txt\n      expect: {contains: 'goodbye'}\n", "", 1)
	if _, err := runsheet.Parse([]byte(sheet), nil); err == nil || !strings.Contains(err.Error(), "verify: required") {
		t.Errorf("Parse = %v", err)
	}
}

func TestEditFromWordsOffersDoneAndEscalateOnly(t *testing.T) {
	engine, _, replay, _ := wordsEngine(t, wordsSheet, doneCall("fix"), doneCall("fix"), doneCall("fix"))
	mustRun(t, engine)
	if enum := string(replay.Requests()[0].Tools[2].Parameters); !strings.Contains(enum, `"enum":["done","escalate"]`) {
		t.Errorf("finish_step = %s", enum)
	}
}

// The step's timeout bounds the model call, not only the verify command.
func TestEditFromWordsStopsAtTheStepTimeout(t *testing.T) {
	sheet := strings.Replace(wordsSheet, "    on_fail: escalate\n", "    on_fail: escalate\n    timeout: 100ms\n", 1)
	ws := newWorkspace(t)
	ws.write("greeting.txt", "greeting = hello\n")
	ws.cfg.Limits.Triage = 0 // a triage call would wait for its own timeout
	engine, _ := ws.engine(sheet, func(o *Options) { o.Model = blockingClient{} })
	start := time.Now()
	outcome := mustRun(t, engine)
	if outcome.Reason != ReasonEditFailed || time.Since(start) > 5*time.Second {
		t.Errorf("outcome = %+v after %s", outcome, time.Since(start))
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "took longer than 100ms") {
		t.Errorf("incident:\n%s", incident)
	}
}

// blockingClient never answers until its context ends.
type blockingClient struct{}

func (blockingClient) Chat(ctx context.Context, _ model.Request) (model.Response, error) {
	<-ctx.Done()
	return model.Response{}, ctx.Err()
}

func (blockingClient) Describe(context.Context) model.Info { return model.Info{} }

func TestASheetWithEditFromWordsNeedsAModel(t *testing.T) {
	ws := newWorkspace(t)
	sheet, err := runsheet.Parse([]byte(wordsSheet), nil)
	if err != nil {
		t.Fatal(err)
	}
	run, err := rundir.Create(ws.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Config: ws.cfg, Sheet: sheet, Run: run}); err == nil || !strings.Contains(err.Error(), "needs a model") {
		t.Errorf("New = %v, want an error that says a model is needed", err)
	}
}

func TestPlanNamesTheModelStep(t *testing.T) {
	engine, _, _, _ := wordsEngine(t, wordsSheet)
	plan, err := engine.Plan()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan[0].Actions, "|"); got != "the model edits greeting.txt: Change the greeting from hello to goodbye.|verify: cat greeting.txt" {
		t.Errorf("actions = %q", got)
	}
}
