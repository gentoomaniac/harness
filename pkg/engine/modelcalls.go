package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gentoomaniac/harness/pkg/agent"
	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/tools"
)

// Failure types of a model call that gave no usable answer; see agent.Outcome.
const (
	ReasonNoFinishStep  = "no_finish_step"
	ReasonInvalidAnswer = "invalid_answer"
	ReasonLimit         = "limit"
)

const triagePrompt = `You are the triage judge of a script runner. A step of a fixed run sheet failed. ` +
	`You do not run commands and you do not decide whether the step succeeded: the runner checks that itself. ` +
	`Choose what the runner does next and answer only by calling finish_step.`

// failureMeanings say in a line what each failure type is, so a small model need not guess.
var failureMeanings = map[string]string{
	ReasonExpectFailed:     "the command ran, but its result did not match what the sheet expects",
	ReasonStale:            "the job's status did not show a fresh run of this job",
	ReasonTimeout:          "the step took longer than its timeout",
	ReasonKilled:           "the command was killed by a signal",
	ReasonRefused:          "the runner refused to start the command",
	ReasonCaptureFailed:    "a value the sheet wants from the output was not found",
	ReasonEditFailed:       "the edit could not be made",
	ReasonCommitFailed:     "the git commit failed",
	ReasonJobFailed:        "the job reported a failure",
	ReasonStatusUnreliable: "the job's status could not be trusted",
	ReasonNoFinishStep:     "the model gave no usable answer",
	ReasonInvalidAnswer:    "the model gave no valid answer",
	ReasonLimit:            "the model asked for more tool calls than allowed",
}

// Caps on the command-derived parts of the triage prompt: they are untrusted text that a small
// model must not drown in.
const (
	maxPromptLineRunes = 300
	maxPromptFailures  = 5
)

// modelTriager is the Triager of an engine with a model: one agent call per failed step.
type modelTriager struct {
	engine *Engine
}

// Triage asks the model what to do. A call that ends without a valid answer is an escalation
// with the reason in its notes; a model that cannot be asked is an error (the engine turns it
// into an escalation as well).
func (t modelTriager) Triage(ctx context.Context, input TriageInput) (TriageDecision, error) {
	step := input.Step
	fixIDs := slices.Sorted(maps.Keys(step.KnownFixes))
	decisions := []string{tools.DecisionRetry, tools.DecisionEscalate}
	if len(fixIDs) > 0 {
		decisions = []string{tools.DecisionRetry, tools.DecisionFix, tools.DecisionEscalate}
	}
	result, err := t.engine.agent.Run(ctx, agent.Call{
		Role: "triage", System: triagePrompt, StepID: step.ID, Title: step.Title, Attempt: input.Attempt,
		Task: triageTask(input), PreviousResult: input.PreviousResult, Output: input.Output,
		Decisions: decisions, FixIDs: fixIDs, Tools: t.engine.mcpTools(ctx, step, input.Attempt),
	})
	if err != nil {
		return TriageDecision{}, err
	}
	if result.Outcome != agent.OutcomeFinished {
		return TriageDecision{Decision: DecisionEscalate, Notes: "the model gave no usable answer: " + result.Detail}, nil
	}
	return TriageDecision{
		Decision: Decision(result.Finish.Decision), FixID: result.Finish.FixID,
		Notes: joinLines(result.Finish.ResultLine, result.Finish.Notes),
	}, nil
}

// mcpTools returns the MCP tools the step's model_tools allow. One that cannot be offered (its
// server does not start, or has no such tool) is told in a warning, and the call goes on without it.
func (e *Engine) mcpTools(ctx context.Context, step runsheet.Step, attempt int) []tools.Tool {
	if len(step.ModelTools) == 0 {
		return nil
	}
	offered, problems := e.mcp.Tools(ctx, step.ModelTools)
	for _, problem := range problems {
		// A run folder that cannot be written fails the next write, which does return its error.
		_ = e.event(rundir.EventWarning, step.ID, attempt, map[string]any{"message": "MCP tool left out: " + problem})
	}
	return offered
}

// triageTask tells the model what failed, what has been tried and which answers are open to it.
func triageTask(input TriageInput) string {
	step := input.Step
	retriesUsed := step.Retries - input.RetriesLeft
	var task strings.Builder

	if input.Attempt == 1 && retriesUsed == 0 {
		task.WriteString("This is the first failure; no retry has run yet.\n")
	} else {
		fmt.Fprintf(&task, "This is attempt %d.\n", input.Attempt)
	}
	fmt.Fprintf(&task, "Retries used: %d of %d (%d left). The step's on_fail is %s.\n", retriesUsed, step.Retries, input.RetriesLeft, step.OnFail)
	fmt.Fprintf(&task, "Failure type: %s", input.Reason)
	if meaning, known := failureMeanings[input.Reason]; known {
		fmt.Fprintf(&task, " (%s)", meaning)
	}
	task.WriteString(".\n")
	if input.Command != "" {
		fmt.Fprintf(&task, "What ran: %s\n", capout.OneLine(input.Command, maxPromptLineRunes))
	}
	for i, failure := range input.Failures {
		if i == maxPromptFailures {
			fmt.Fprintf(&task, "Failed check: and %d more\n", len(input.Failures)-i)
			break
		}
		fmt.Fprintf(&task, "Failed check: %s\n", capout.OneLine(failure, maxPromptLineRunes))
	}
	if input.LastLine != "" {
		fmt.Fprintf(&task, "Last line of its output: %s\n", capout.OneLine(input.LastLine, maxPromptLineRunes))
	}

	if len(step.KnownFixes) > 0 {
		task.WriteString("\nKnown fixes (name one in fix_id):\n")
		for _, id := range slices.Sorted(maps.Keys(step.KnownFixes)) {
			fmt.Fprintf(&task, "- %s: %s\n", id, capout.OneLine(describeFix(step.KnownFixes[id]), maxPromptLineRunes))
		}
	}

	task.WriteString("\nDecide:\n")
	if input.RetriesLeft > 0 {
		task.WriteString("- retry when the failure looks temporary (a flaky test, a timeout, a busy machine).\n")
	} else {
		task.WriteString("- retry is not possible: the step has no retries left.\n")
	}
	if len(step.KnownFixes) > 0 {
		task.WriteString("- fix when one known fix names the cause of this failure.\n")
	}
	task.WriteString("- escalate when you cannot tell, or nothing above fits.\n")
	return task.String()
}

// describeFix is a known fix in one line for the model.
func describeFix(steps []runsheet.Step) string {
	var parts []string
	for _, step := range steps {
		switch step.Kind {
		case runsheet.KindEdit:
			parts = append(parts, fmt.Sprintf("edit %s, replace %q with %q", step.File, step.Old, step.New))
		default:
			parts = append(parts, "run "+step.Command)
		}
	}
	return strings.Join(parts, "; then ")
}

func joinLines(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "\n")
}
