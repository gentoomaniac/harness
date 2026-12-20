package agent

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/pathguard"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/tools"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const finishRetry = `{"step_id":"build","decision":"retry","result_line":"flaky test","notes":"looks transient"}`

type fixture struct {
	t      *testing.T
	root   string
	run    *rundir.Run
	replay *model.Replay
	agent  *Agent
}

// clientFunc is a model.Client that answers with a function.
type clientFunc func(ctx context.Context) (model.Response, error)

func (c clientFunc) Chat(ctx context.Context, _ model.Request) (model.Response, error) { return c(ctx) }

func (c clientFunc) Describe(context.Context) model.Info { return model.Info{} }

func newFixture(t *testing.T, responses ...model.Response) *fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run, err := rundir.Create(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	replay := model.NewReplay(responses...)
	return &fixture{t: t, root: root, run: run, replay: replay, agent: &Agent{
		Client: replay, RunDir: run, Limits: Limits{Nudges: 2, ToolRounds: 3, ToolCallsPerResponse: 8, ToolCalls: 24, OutputLines: 40, OutputBytes: 4096},
	}}
}

func (f *fixture) call() Call {
	return Call{
		Role: "triage", System: "You judge failed steps.", StepID: "build", Title: "Build it", Attempt: 1, Task: "The command `make` failed.",
		Decisions: []string{tools.DecisionDone, tools.DecisionRetry, tools.DecisionFix, tools.DecisionEscalate}, FixIDs: []string{"clean"},
	}
}

func (f *fixture) files(named ...string) tools.Files {
	f.t.Helper()
	guard, err := pathguard.New(f.root, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return tools.NewFiles(guard, f.root, named, 1000, 1<<20, 1<<20)
}

func (f *fixture) eventTypes() []string {
	f.t.Helper()
	events, err := f.run.ReadEvents()
	if err != nil {
		f.t.Fatal(err)
	}
	var types []string
	for _, event := range events {
		types = append(types, event["type"].(string))
	}
	return types
}

func (f *fixture) record(result Result) map[string]any {
	f.t.Helper()
	content, err := os.ReadFile(result.Record)
	if err != nil {
		f.t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(content, &record); err != nil {
		f.t.Fatal(err)
	}
	return record
}

func TestAValidFinishStepEndsTheCall(t *testing.T) {
	f := newFixture(t, model.ToolResponse("finish_step", finishRetry))
	call := f.call()
	call.PreviousResult = "STATUS ok"
	call.Output = "FAIL: TestX\n"
	result, err := f.agent.Run(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != OutcomeFinished || result.Finish.Decision != "retry" || result.Finish.Notes != "looks transient" || result.Nudges != 0 {
		t.Errorf("result = %+v", result)
	}
	if want := f.run.Path("model", "build-1.json"); result.Record != want {
		t.Errorf("record = %s, want %s", result.Record, want)
	}

	requests := f.replay.Requests()
	user := requests[0].Messages[1].Content
	for _, want := range []string{"Step build: Build it", "The command `make` failed.", "Result line of the step before: STATUS ok", "Output:\nFAIL: TestX", `step_id "build"`} {
		if !strings.Contains(user, want) {
			t.Errorf("first message lacks %q:\n%s", want, user)
		}
	}
	if requests[0].Messages[0].Role != model.RoleSystem || len(requests[0].Tools) != 1 || requests[0].Tools[0].Name != "finish_step" {
		t.Errorf("request = %+v", requests[0])
	}
	if got := strings.Join(f.eventTypes(), " "); got != "model_call model_result" {
		t.Errorf("events = %s", got)
	}
}

// AT 4: a model that only answers with text is nudged twice, then the call ends.
func TestTextOnlyAnswersAreNudgedTwiceThenTheCallEnds(t *testing.T) {
	f := newFixture(t, model.TextResponse("I will continue in the next reply."), model.TextResponse("Still thinking."), model.TextResponse("More soon."))
	result, err := f.agent.Run(context.Background(), f.call())
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != OutcomeNoFinishStep || result.Nudges != 2 || !strings.Contains(result.Detail, "after 2 nudges") {
		t.Errorf("result = %+v", result)
	}
	requests := f.replay.Requests()
	if len(requests) != 3 {
		t.Fatalf("%d requests, want 3", len(requests))
	}
	last := requests[2].Messages
	if nudge := last[len(last)-1]; nudge.Role != model.RoleUser || !strings.HasPrefix(nudge.Content, "Call finish_step for step build now: ") {
		t.Errorf("last message = %+v", nudge)
	}
	if got := strings.Join(f.eventTypes(), " "); got != "model_call nudge model_call nudge model_call model_result" {
		t.Errorf("events = %s", got)
	}
}

func TestNudgesOfZeroEndTheCallAtOnce(t *testing.T) {
	f := newFixture(t, model.TextResponse("later"))
	f.agent.Limits.Nudges = 0
	result, err := f.agent.Run(context.Background(), f.call())
	if err != nil || result.Outcome != OutcomeNoFinishStep || len(f.replay.Requests()) != 1 {
		t.Errorf("result = %+v, %v", result, err)
	}
}

func TestAnInvalidFinishStepCountsAsANudge(t *testing.T) {
	f := newFixture(t,
		model.ToolResponse("finish_step", `{"step_id":"other","decision":"retry","result_line":"x"}`),
		model.ToolResponse("finish_step", `{"step_id":"build","decision":"fix","result_line":"x","fix_id":"nope"}`),
		model.ToolResponse("finish_step", finishRetry),
	)
	result, err := f.agent.Run(context.Background(), f.call())
	if err != nil || result.Outcome != OutcomeFinished || result.Nudges != 2 {
		t.Fatalf("result = %+v, %v", result, err)
	}
	messages := f.replay.Requests()[2].Messages
	// system, user, assistant call, tool error, nudge, assistant call, tool error, nudge
	if len(messages) != 8 || messages[3].Role != model.RoleTool || !strings.Contains(messages[3].Content, `step_id must be "build"`) ||
		!strings.Contains(messages[7].Content, "Call finish_step for step build now: fix_id must be one of clean") {
		t.Errorf("messages = %+v", messages)
	}
}

func TestInvalidFinishStepsUseUpTheNudges(t *testing.T) {
	bad := model.ToolResponse("finish_step", `{"step_id":"build","decision":"maybe","result_line":"x"}`)
	f := newFixture(t, bad, bad, bad)
	result, err := f.agent.Run(context.Background(), f.call())
	if err != nil || result.Outcome != OutcomeInvalidAnswer || result.Nudges != 2 {
		t.Errorf("result = %+v, %v", result, err)
	}
}

func TestToolRoundsAreCapped(t *testing.T) {
	read := model.ToolResponse("read_excerpt", `{"file":"a.txt"}`)
	f := newFixture(t, read, read, read, read, model.ToolResponse("finish_step", finishRetry))
	if err := os.WriteFile(filepath.Join(f.root, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := f.call()
	call.Files = f.files("a.txt")
	result, err := f.agent.Run(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	// Three rounds are allowed; the fourth ask ends the call without running the tool, and
	// without counting as a nudge.
	if result.Outcome != OutcomeToolRoundLimit || result.ToolRounds != 3 || result.Nudges != 0 || len(f.replay.Requests()) != 4 {
		t.Errorf("result = %+v, %d requests", result, len(f.replay.Requests()))
	}
}

func TestToolCallsAreCapped(t *testing.T) {
	read := func(count int) model.Response {
		response := model.ToolResponse("read_excerpt", `{"file":"a.txt"}`)
		for range count - 1 {
			response.Message.ToolCalls = append(response.Message.ToolCalls, response.Message.ToolCalls[0])
		}
		return response
	}
	setup := func(limits func(*Limits), responses ...model.Response) (*fixture, Result) {
		f := newFixture(t, responses...)
		limits(&f.agent.Limits)
		if err := os.WriteFile(filepath.Join(f.root, "a.txt"), []byte("one\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		call := f.call()
		call.Files = f.files("a.txt")
		result, err := f.agent.Run(context.Background(), call)
		if err != nil {
			t.Fatal(err)
		}
		return f, result
	}

	t.Run("per answer", func(t *testing.T) {
		f, result := setup(func(l *Limits) { l.ToolCallsPerResponse = 2 }, read(3), model.ToolResponse("finish_step", finishRetry))
		if result.Outcome != OutcomeFinished || result.ToolCalls != 2 {
			t.Errorf("result = %+v", result)
		}
		messages := f.replay.Requests()[1].Messages // system, user, assistant, 3 tool answers
		if got := messages[5].Content; !strings.Contains(got, "at most 2 tool calls in one answer; this one was not run") {
			t.Errorf("third answer = %q", got)
		}
		if got := messages[4].Content; got != "one\n" {
			t.Errorf("second answer = %q", got)
		}
	})
	t.Run("per call", func(t *testing.T) {
		_, result := setup(func(l *Limits) { l.ToolCalls = 3; l.ToolRounds = 10 }, read(2), read(2), read(2), model.ToolResponse("finish_step", finishRetry))
		if result.Outcome != OutcomeToolRoundLimit || result.ToolCalls != 3 || !strings.Contains(result.Detail, "more than 3 tool calls") {
			t.Errorf("result = %+v", result)
		}
	})
}

// A tool call that starts after the deadline or a cancel must not run.
func TestNoToolRunsAfterTheContextEnded(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.agent.Client = clientFunc(func(ctx context.Context) (model.Response, error) {
		cancel()
		return model.ToolResponse("edit", `{"file":"a.txt","old":"one","new":"two"}`), nil
	})
	path := filepath.Join(f.root, "a.txt")
	if err := os.WriteFile(path, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := f.call()
	call.AllowEdit = true
	call.Files = f.files("a.txt")
	_, err := f.agent.Run(ctx, call)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "one\n" {
		t.Errorf("the edit ran: %q", got)
	}
}

func TestACallHasADeadline(t *testing.T) {
	f := newFixture(t)
	f.agent.Client = clientFunc(func(ctx context.Context) (model.Response, error) {
		<-ctx.Done()
		return model.Response{}, ctx.Err()
	})
	f.agent.Limits.Timeout = time.Hour
	call := f.call()
	call.Timeout = 20 * time.Millisecond // the call's own limit wins
	result, err := f.agent.Run(context.Background(), call)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "took longer than 20ms") || result.Outcome != OutcomeError {
		t.Errorf("result = %+v, err = %v", result, err)
	}
}

func TestTheFirstMessageHasABoundWhateverTheInputs(t *testing.T) {
	f := newFixture(t, model.ToolResponse("finish_step", finishRetry))
	huge := strings.Repeat("x\ny \x1b[31m", 200_000)
	call := f.call()
	call.Title = huge
	call.PreviousResult = huge
	call.Output = huge
	if _, err := f.agent.Run(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	user := f.replay.Requests()[0].Messages[1].Content
	if len(user) > maxPromptBytes {
		t.Errorf("the message has %d bytes", len(user))
	}
	if !strings.HasSuffix(user, `End by calling finish_step with step_id "build".`) || !strings.HasPrefix(user, "Step build: ") {
		t.Errorf("header or footer lost: %.80q ... %.80q", user, user[len(user)-80:])
	}
	if strings.ContainsRune(user, 0x1b) {
		t.Error("an escape character reached the model")
	}
	for _, line := range strings.Split(user, "\n") {
		if strings.HasPrefix(line, "Step build: ") && len(line) > maxLineRunes+len("Step build: ") {
			t.Errorf("the title line has %d bytes", len(line))
		}
		if strings.HasPrefix(line, "Result line of the step before: ") && len(line) > maxLineRunes+len("Result line of the step before: ") {
			t.Errorf("the previous result line has %d bytes", len(line))
		}
	}
	if strings.Count(user, "Result line of the step before:") != 1 || !strings.Contains(user, "\nOutput:\n") {
		t.Errorf("the message is not what it should be:\n%.400s", user)
	}
}

func TestTheOutputGivesWayBeforeTheTask(t *testing.T) {
	f := newFixture(t, model.ToolResponse("finish_step", finishRetry))
	call := f.call()
	call.Task = strings.Repeat("t", maxPromptBytes-300)
	call.Output = strings.Repeat("line\n", 2000)
	if _, err := f.agent.Run(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	user := f.replay.Requests()[0].Messages[1].Content
	if len(user) > maxPromptBytes || !strings.Contains(user, strings.Repeat("t", maxPromptBytes-300)) || strings.Contains(user, "Output:") {
		t.Errorf("the task was cut or the output kept: %d bytes", len(user))
	}
}

func TestRecordsArePrivate(t *testing.T) {
	f := newFixture(t, model.ToolResponse("finish_step", finishRetry))
	result, err := f.agent.Run(context.Background(), f.call())
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(result.Record); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("record mode = %v, %v", info.Mode().Perm(), err)
	}
}

func TestToolResultsAreCappedLikeCommandOutput(t *testing.T) {
	f := newFixture(t, model.ToolResponse("read_excerpt", `{"file":"big.txt","lines":200}`), model.ToolResponse("finish_step", finishRetry))
	var lines []string
	for i := range 200 {
		lines = append(lines, "line "+strings.Repeat("x", i%7))
	}
	if err := os.WriteFile(filepath.Join(f.root, "big.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := f.call()
	call.Files = f.files("big.txt")
	if _, err := f.agent.Run(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	toolMessage := f.replay.Requests()[1].Messages[3]
	got := strings.Split(strings.TrimSuffix(toolMessage.Content, "\n"), "\n")
	if toolMessage.Role != model.RoleTool || len(got) != 41 || !strings.HasPrefix(got[0], "[cut 160 lines") {
		t.Errorf("tool message has %d lines, first %q", len(got), got[0])
	}
}

func TestToolErrorsGoBackToTheModel(t *testing.T) {
	f := newFixture(t,
		model.ToolResponse("read_excerpt", `{"file":"secret.txt"}`),
		model.ToolResponse("rm_rf", `{}`),
		model.ToolResponse("finish_step", finishRetry),
	)
	call := f.call()
	call.Files = f.files("a.txt")
	result, err := f.agent.Run(context.Background(), call)
	if err != nil || result.Outcome != OutcomeFinished {
		t.Fatalf("result = %+v, %v", result, err)
	}
	messages := f.replay.Requests()[2].Messages
	if !strings.Contains(messages[3].Content, "error: secret.txt is not one of the files this step names") ||
		!strings.Contains(messages[5].Content, `error: there is no tool "rm_rf"`) {
		t.Errorf("tool messages = %q, %q", messages[3].Content, messages[5].Content)
	}
}

func TestEditIsOfferedOnlyWhenAllowed(t *testing.T) {
	f := newFixture(t, model.ToolResponse("finish_step", finishRetry))
	call := f.call()
	call.Files = f.files("a.txt")
	if _, err := f.agent.Run(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, def := range f.replay.Requests()[0].Tools {
		names = append(names, def.Name)
	}
	if got := strings.Join(names, ","); got != "read_excerpt,finish_step" {
		t.Errorf("tools = %s", got)
	}

	f = newFixture(t, model.ToolResponse("finish_step", finishRetry))
	call.AllowEdit = true
	call.Files = f.files("a.txt")
	if _, err := f.agent.Run(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	names = nil
	for _, def := range f.replay.Requests()[0].Tools {
		names = append(names, def.Name)
	}
	if got := strings.Join(names, ","); got != "edit,read_excerpt,finish_step" {
		t.Errorf("tools = %s", got)
	}
}

func TestEditsAreCounted(t *testing.T) {
	f := newFixture(t,
		model.ToolResponse("edit", `{"file":"a.txt","old":"one","new":"two"}`),
		model.ToolResponse("edit", `{"file":"a.txt","old":"nothing","new":"x"}`),
		model.ToolResponse("finish_step", `{"step_id":"build","decision":"done","result_line":"edited"}`),
	)
	if err := os.WriteFile(filepath.Join(f.root, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := f.call()
	call.AllowEdit = true
	call.Files = f.files("a.txt")
	result, err := f.agent.Run(context.Background(), call)
	if err != nil || result.Edits != 1 || result.ToolRounds != 2 {
		t.Errorf("result = %+v, %v", result, err)
	}
}

func TestAModelThatCannotBeAskedIsAnErrorWithARecord(t *testing.T) {
	f := newFixture(t) // no responses: the replay fails at the first request
	result, err := f.agent.Run(context.Background(), f.call())
	if !errors.Is(err, model.ErrReplayExhausted) || result.Outcome != OutcomeError {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if record := f.record(result); record["outcome"] != "error" || !strings.Contains(record["detail"].(string), "no more responses") {
		t.Errorf("record = %v", record)
	}
}

func TestEachCallOfAStepGetsItsOwnRecord(t *testing.T) {
	f := newFixture(t, model.ToolResponse("finish_step", finishRetry), model.ToolResponse("finish_step", finishRetry))
	first, _ := f.agent.Run(context.Background(), f.call())
	second, _ := f.agent.Run(context.Background(), f.call())
	if filepath.Base(first.Record) != "build-1.json" || filepath.Base(second.Record) != "build-2.json" {
		t.Errorf("records = %s, %s", first.Record, second.Record)
	}
}

// TestRecordGolden pins the content of model/<step>-<n>.json, which later training reads. Run
// with -update to rewrite it after a deliberate change.
func TestRecordGolden(t *testing.T) {
	retry := model.ToolResponse("read_excerpt", `{"file":"a.txt"}`)
	retry.Usage = model.Usage{PromptTokens: 100, CompletionTokens: 10}
	retry.Timings.Total = 2000000
	final := model.ToolResponse("finish_step", finishRetry)
	final.Usage = model.Usage{PromptTokens: 150, CompletionTokens: 20}
	final.Timings.Total = 3000000
	f := newFixture(t, model.TextResponse("let me think"), retry, final)
	if err := os.WriteFile(filepath.Join(f.root, "a.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.agent.Options = model.Options{Temperature: 0, Seed: 42}
	call := f.call()
	call.Files = f.files("a.txt")
	call.Output = "FAIL: TestX\n"
	result, err := f.agent.Run(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(result.Record)
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "record.golden.json")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("record differs from %s (run with -update to accept):\n%s", golden, got)
	}
}
