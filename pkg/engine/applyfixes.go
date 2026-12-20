package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/tools"
)

// runApplyFixesStep applies a fix list (design.md §5): every edit exactly once or none, then the
// step's verify command, then, if the step has a commit_message, one commit of exactly the
// files the edits changed. A failure after the edits puts the files back, so the step can be
// run again and the working tree holds no half-applied fix.
//
// The fix list is untrusted: it is read through the guard, capped in size and length, and
// every path in it goes through the same guard as an edit step's.
func (e *Engine) runApplyFixesStep(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	path := step.Fixes
	if path == "" {
		path = e.state.PendingFixes
	}
	if path == "" {
		return stepResult{Command: "apply_fixes: no fix list to apply"}, nil
	}
	description := "apply_fixes " + path
	limits := e.opts.Config.Limits

	data, err := tools.ReadFile(e.guard, e.workDir, path, int64(limits.FixBytes))
	if err != nil {
		return failed(description, ReasonEditFailed, "read the fix list: "+err.Error()), nil
	}
	list, err := runsheet.ParseFixList(data, limits.FixesPerRound)
	if err != nil {
		return failed(description, ReasonEditFailed, fmt.Sprintf("%s is not a valid fix list: %v", path, err)), nil
	}

	edits := make([]tools.Edit, len(list.Edits))
	var files []string // each changed file once, as an absolute path for the commit
	for i, edit := range list.Edits {
		edits[i] = tools.Edit{File: edit.File, Old: edit.Old, New: edit.New}
		absolute, err := e.guard.ResolveFrom(e.workDir, edit.File)
		if err != nil {
			return failed(description, ReasonRefused, fmt.Sprintf("edit %d: %v", i+1, err)), nil
		}
		if !slices.Contains(files, absolute) {
			files = append(files, absolute)
		}
	}
	undo, err := tools.ApplyEdits(ctx, e.guard, e.workDir, edits, int64(limits.FixBytes))
	if err != nil {
		return failed(description, ReasonEditFailed, "nothing was applied: "+err.Error()), nil
	}
	if err := e.event(rundir.EventFixesApplied, step.ID, attempt, map[string]any{"edits": len(edits), "files": files}); err != nil {
		return stepResult{}, errors.Join(err, undo())
	}

	result, err := e.verify(ctx, step, attempt, description)
	if err == nil && result.ok() && step.CommitMessage != "" {
		commit := runsheet.Step{ID: step.ID, Kind: runsheet.KindCommit, Files: files, Message: step.CommitMessage, Timeout: step.Timeout}
		result, err = e.runCommitStep(ctx, commit, attempt)
	}
	if err == nil && result.ok() && step.Fixes == "" {
		e.state.PendingFixes = "" // applied; the cursor moves on with the next write
	}
	if err != nil || !result.ok() {
		if undoErr := undo(); undoErr != nil {
			result.Failures = append(result.Failures, "the edits could not be undone: "+undoErr.Error())
		}
	}
	return result, err
}
