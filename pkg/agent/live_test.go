package agent

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// TestLiveTriageCall makes one real triage call against a local Ollama. It runs only with
// HARNESS_LIVE=1: the GPU is shared, so check `curl -s 127.0.0.1:11434/api/ps` first and run it
// when no model is loaded. It checks only that a valid finish_step came back.
func TestLiveTriageCall(t *testing.T) {
	if os.Getenv("HARNESS_LIVE") != "1" {
		t.Skip("set HARNESS_LIVE=1 to call the real model at http://127.0.0.1:11434")
	}
	client, err := model.New(model.Profile{
		API: model.APIOllama, Endpoint: "http://127.0.0.1:11434", Name: "qwen2.5:7b-instruct", Context: 8192, Timeout: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := rundir.Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	agent := &Agent{Client: client, RunDir: run, Limits: Limits{Nudges: 2, ToolRounds: 12, ToolCallsPerResponse: 8, ToolCalls: 24, OutputLines: 40, OutputBytes: 4096}}
	result, err := agent.Run(context.Background(), Call{
		Role: "triage", StepID: "build", Title: "Build the site", Attempt: 1,
		System: "You are the triage judge of a script runner. A step of a fixed run sheet failed. Choose what the runner does next and answer only by calling finish_step.",
		Task: "This is the first failure; no retry has run yet.\nRetries used: 0 of 1 (1 left). The step's on_fail is stop.\n" +
			"Failure type: expect_failed (the command ran, but its result did not match what the sheet expects).\n" +
			"What ran: make site\nFailed check: last line \"error: connection reset by peer\" does not match \"^OK$\"\n\n" +
			"Decide:\n- retry when the failure looks temporary (a flaky test, a timeout, a busy machine).\n- escalate when you cannot tell, or nothing above fits.\n",
		Decisions: []string{"retry", "escalate"},
		Output:    "fetching https://example.invalid/data\nerror: connection reset by peer\n",
	})
	t.Logf("outcome %s, decision %q, notes %q, nudges %d, tokens %d/%d, model time %s, record %s",
		result.Outcome, result.Finish.Decision, result.Finish.Notes, result.Nudges, result.Usage.PromptTokens, result.Usage.CompletionTokens, result.ModelTime, result.Record)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != OutcomeFinished {
		t.Errorf("no valid finish_step: %s", result.Detail)
	}
}
