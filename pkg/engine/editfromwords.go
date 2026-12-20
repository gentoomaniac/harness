package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/gentoomaniac/harness/pkg/agent"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/tools"
)

const editPrompt = `You make one small edit to files, described in words, for a script runner. ` +
	`Use read_excerpt to look at the files you may touch and edit to change them; edit needs the old text exactly once. ` +
	`Make only the change that was asked for. When you have made it, or if you cannot make it, answer by calling finish_step. ` +
	`The runner checks the result itself.`

// runEditFromWordsStep lets the model make the edit the step describes, with read_excerpt and
// edit on the files the step names. The model's answer is not believed: the step passes only
// if `verify` passes (the sheet must have one). Edits already made stay when the step fails;
// the step's retries or a person take it from there.
func (e *Engine) runEditFromWordsStep(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	description := "edit_from_words " + strings.Join(step.Files, ", ")
	limits := e.opts.Config.Limits
	result, err := e.agent.Run(ctx, agent.Call{
		Role: "edit_from_words", System: editPrompt, StepID: step.ID, Title: step.Title, Attempt: attempt,
		Task: editTask(step), PreviousResult: e.previousResult,
		Files:     tools.NewFiles(e.guard, e.workDir, step.Files, limits.OutputLines, limits.OutputBytes, int64(limits.FixBytes)),
		AllowEdit: true, Decisions: []string{tools.DecisionDone, tools.DecisionEscalate},
		Tools:   e.mcpTools(ctx, step, attempt),
		Timeout: step.Timeout.Std(),
	})
	if ctx.Err() != nil {
		return stepResult{}, ctx.Err()
	}
	if err != nil {
		return failed(description, ReasonEditFailed, "the model call failed: "+err.Error()), nil
	}
	switch {
	case result.Outcome == agent.OutcomeNoFinishStep:
		return failed(description, ReasonNoFinishStep, result.Detail), nil
	case result.Outcome == agent.OutcomeInvalidAnswer:
		return failed(description, ReasonInvalidAnswer, result.Detail), nil
	case result.Outcome == agent.OutcomeToolRoundLimit:
		return failed(description, ReasonLimit, result.Detail), nil
	case result.Finish.Decision != tools.DecisionDone:
		return failed(description, ReasonEditFailed, "the model did not finish the edit: "+joinLines(result.Finish.ResultLine, result.Finish.Notes)), nil
	}
	return e.verify(ctx, step, attempt, description)
}

// editTask is the step's words, with the anchor and the files the model may touch.
func editTask(step runsheet.Step) string {
	var task strings.Builder
	fmt.Fprintf(&task, "Make this edit: %s\n", step.Instruction)
	if step.Anchor != "" {
		fmt.Fprintf(&task, "Look for this text to find the place: %s\n", step.Anchor)
	}
	fmt.Fprintf(&task, "You may read and edit only these files: %s\n", strings.Join(step.Files, ", "))
	task.WriteString("When the edit is made, call finish_step with decision done. If you cannot make it, use decision escalate.\n")
	return task.String()
}
