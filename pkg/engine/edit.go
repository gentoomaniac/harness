package engine

import (
	"context"

	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/tools"
)

// runEditStep replaces the one occurrence of `old` in the file by `new`, then runs `verify`.
func (e *Engine) runEditStep(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	description := "edit " + step.File
	if err := tools.ReplaceOnce(ctx, e.guard, e.workDir, step.File, step.Old, step.New, int64(e.opts.Config.Limits.FixBytes)); err != nil {
		return failed(description, ReasonEditFailed, err.Error()), nil
	}
	return e.verify(ctx, step, attempt, description)
}

// verify runs the step's verify command after an edit; a step without one passes.
func (e *Engine) verify(ctx context.Context, step runsheet.Step, attempt int, description string) (stepResult, error) {
	if step.Verify == nil {
		return stepResult{Command: description}, nil
	}
	logPath, err := e.artifactPath(step.ID+"-verify", attempt, ".log")
	if err != nil {
		return stepResult{}, err
	}
	return e.runChecked(ctx, nil, step.ID, attempt, step.Verify.Command, step.Timeout.Std(), step.Verify.Expect, logPath)
}
