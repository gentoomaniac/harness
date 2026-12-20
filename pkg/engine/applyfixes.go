package engine

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/tools"
)

// runApplyFixesStep applies a fix list (design.md §5, R9). The list is untrusted: it is read
// through the guard, capped, validated like a run sheet, and its paths may not reach the files
// that drive the run (§7). The steps run in this order:
//
//  1. every exact `edit` step, all or none: all are checked in memory first, then written;
//  2. each `edit_from_words` step, through the model agent, with its own `verify`;
//  3. the step's own `verify`;
//  4. one commit of exactly the files whose content changed in the end: a file whose edits
//     cancel out is not committed.
//
// All of it runs inside the transaction of fixtxn.go: the originals are backed up before the
// first write, a failure anywhere puts every file back, and a crash is repaired on resume.
// Each commit carries the trailer "Harness-Run: <run> round <n>", by which a resume knows it.
func (e *Engine) runApplyFixesStep(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	path := step.Fixes
	if path == "" {
		path = e.state.PendingFixes
	}
	description := "apply_fixes " + path
	dir := e.fixDir(e.state.JudgeRound)

	// A transaction of this step is finished before anything else is asked, also when no fix
	// list is pending any more: after the commit the follow-up may still have to be started.
	txn, err := e.loadFixTxn(dir)
	if err != nil {
		return failed(description, ReasonRecoveryRequired,
			fmt.Sprintf("the transaction record in %s cannot be read (%v); the originals of the files are in %s", dir, err, filepath.Join(dir, fixBackupFolder))), nil
	}
	if txn != nil && txn.StepID == step.ID {
		if txn.Phase != fixRolledBack && txn.Phase != fixCommitted {
			if result, err := e.recoverFixes(ctx, dir, txn); err != nil || !result.ok() {
				return result, err
			}
		}
		if txn.Phase == fixCommitted {
			return e.finishFixes(ctx, step, attempt, txn, description)
		}
	}
	if path == "" {
		return stepResult{Command: "apply_fixes: no fix list to apply"}, nil
	}
	return e.applyFixList(ctx, step, attempt, path, dir, description)
}

// applyFixList is a fresh application of the fix list at path.
func (e *Engine) applyFixList(ctx context.Context, step runsheet.Step, attempt int, path, dir, description string) (stepResult, error) {
	limits := e.opts.Config.Limits
	maxFileBytes := int64(limits.FixBytes)
	if err := e.protect(path); err != nil {
		return stepResult{}, err
	}
	if step.Then != "" {
		// Before any file changes: a follow-up that cannot start must not be found out after
		// the commit. Its name may come from a capture, which protectOwnFiles could not know,
		// so it is protected here, before any fix is planned.
		followup, err := e.loadFollowupSheet(step)
		if err != nil {
			return failed(description, ReasonRefused, "then: "+err.Error()), nil
		}
		if err := e.protect(followup); err != nil {
			return stepResult{}, err
		}
	}
	data, err := tools.ReadFile(e.guard, e.workDir, path, maxFileBytes)
	if err != nil {
		return failed(description, ReasonEditFailed, "read the fix list: "+err.Error()), nil
	}
	list, err := runsheet.ParseFixList(data, limits.FixesPerRound)
	if err != nil {
		return failed(description, ReasonEditFailed, fmt.Sprintf("%s is not a valid fix list: %v", path, err)), nil
	}

	// The list's steps run under the apply_fixes step's timeout, and under names that cannot be
	// mistaken for the sheet's own steps in logs and model records.
	var edits []tools.Edit
	var exactSteps, wordSteps []runsheet.Step
	for _, fixStep := range list.Steps {
		fixStep.ID = step.ID + "-" + fixStep.ID
		fixStep.Timeout = step.Timeout
		if fixStep.Kind == runsheet.KindEdit {
			edits = append(edits, tools.Edit{File: fixStep.File, Old: fixStep.Old, New: fixStep.New})
			exactSteps = append(exactSteps, fixStep)
		} else {
			wordSteps = append(wordSteps, fixStep)
		}
	}
	if len(wordSteps) > 0 && e.agent == nil {
		return failed(description, ReasonEditFailed, "the fix list has edit_from_words steps and no model is configured"), nil
	}

	// Each path is resolved once, here; everything below works on these.
	plan, err := tools.PlanEdits(e.guard, e.workDir, edits, maxFileBytes)
	if err != nil {
		return failed(description, ReasonEditFailed, "nothing was applied: "+err.Error()), nil
	}
	files := slices.Clone(plan.Files)
	for _, wordStep := range wordSteps {
		for _, name := range wordStep.Files {
			rel, err := e.guard.RelUntrustedEdit(e.workDir, name)
			if err != nil {
				return failed(description, ReasonEditFailed, fmt.Sprintf("nothing was applied: step %s: files: %v", wordStep.ID, err)), nil
			}
			if !slices.Contains(files, rel) {
				files = append(files, rel)
			}
		}
	}

	staged, err := e.stagedFixFiles(ctx, files)
	if err != nil {
		return failed(description, ReasonEditFailed, "nothing was applied: "+err.Error()), nil
	}
	if len(staged) > 0 {
		return failed(description, ReasonEditFailed, "nothing was applied: files the fixes touch already have staged changes (unstage them or commit them first): "+strings.Join(staged, ", ")), nil
	}

	txn := &fixTxn{
		StepID: step.ID, Round: e.state.JudgeRound, Steps: len(list.Steps),
		Trailer: fmt.Sprintf("%s: %s round %d", trailerKey, e.run.ID, e.state.JudgeRound),
	}
	if err := e.startFixTxn(dir, txn, files, maxFileBytes); err != nil {
		return failed(description, ReasonEditFailed, "nothing was applied: "+err.Error()), nil
	}
	if err := e.setFixPhase(dir, txn, fixApplying); err != nil {
		return stepResult{}, err
	}

	var crash error
	err = plan.Write(ctx, e.guard, maxFileBytes, func(rel string) error {
		if crash = e.fixStage("wrote " + rel); crash != nil {
			return crash
		}
		if e.hooks.failFixWrite != nil {
			return e.hooks.failFixWrite(rel)
		}
		return nil
	})
	if crash != nil {
		return stepResult{}, crash
	}
	if err != nil {
		return e.failFixes(dir, txn, failed(description, ReasonEditFailed, "write the edits: "+err.Error()))
	}

	for _, fixStep := range exactSteps {
		result, err := e.verify(ctx, fixStep, attempt, "edit "+fixStep.File)
		if err != nil {
			return stepResult{}, err
		}
		if !result.ok() {
			return e.failFixes(dir, txn, result)
		}
	}
	for _, wordStep := range wordSteps {
		result, err := e.runEditFromWordsStep(ctx, wordStep, attempt)
		if err != nil {
			return stepResult{}, err
		}
		if !result.ok() {
			return e.failFixes(dir, txn, result)
		}
	}
	if err := e.setFixPhase(dir, txn, fixApplied); err != nil {
		return stepResult{}, err
	}

	result, err := e.verify(ctx, step, attempt, description)
	if err != nil {
		return stepResult{}, err
	}
	if !result.ok() {
		return e.failFixes(dir, txn, result)
	}
	if err := e.setFixPhase(dir, txn, fixVerified); err != nil {
		return stepResult{}, err
	}

	for _, file := range txn.Files {
		final, _, err := tools.ReadWithMode(e.guard, file.Path, maxFileBytes)
		if err != nil {
			return e.failFixes(dir, txn, failed(description, ReasonEditFailed, "read back: "+err.Error()))
		}
		if checksum(final) != file.SHA256 {
			txn.Changed = append(txn.Changed, file.Path)
		}
	}
	if len(txn.Changed) > 0 {
		message := cmp.Or(list.CommitMessage, step.CommitMessage, defaultFixCommit) + "\n\n" + txn.Trailer
		result, err := e.commitFixes(ctx, dir, txn, step, attempt, message)
		if err != nil {
			return stepResult{}, err
		}
		if !result.ok() {
			// git can fail after it moved HEAD (a hook that times out), so the history is
			// looked at before the files are put back under a commit that holds the fix.
			commit, findErr := e.findFixCommit(ctx, txn)
			if findErr != nil {
				result.Reason = ReasonRecoveryRequired
				result.Failures = append(result.Failures, ambiguousCommitMessage(txn, findErr))
				return result, nil
			}
			if commit == "" {
				return e.failFixes(dir, txn, result)
			}
			txn.Commit = commit
			err := e.event(rundir.EventWarning, step.ID, attempt, map[string]any{
				"message": fmt.Sprintf("git commit failed (%s) after it made commit %s: the fix counts as committed", strings.Join(result.Failures, "; "), commit),
			})
			if err != nil {
				return stepResult{}, err
			}
		}
	}
	if err := e.setFixPhase(dir, txn, fixCommitted); err != nil {
		return stepResult{}, err
	}
	return e.finishFixes(ctx, step, attempt, txn, description)
}

// commitFixes commits the net-changed files of the transaction with message. HEAD before the
// commit is recorded first, so a resume can tell whether the commit happened.
func (e *Engine) commitFixes(ctx context.Context, dir string, txn *fixTxn, step runsheet.Step, attempt int, message string) (stepResult, error) {
	var err error
	if txn.Head, err = e.gitHead(ctx); err != nil {
		return stepResult{}, err
	}
	if err := e.setFixPhase(dir, txn, fixCommitting); err != nil {
		return stepResult{}, err
	}
	paths := make([]string, len(txn.Changed))
	for i, rel := range txn.Changed {
		paths[i] = filepath.Join(e.opts.Config.Workspace.Root, rel)
	}
	commit := runsheet.Step{ID: step.ID, Kind: runsheet.KindCommit, Files: paths, Message: message, Timeout: step.Timeout}
	result, err := e.runCommitStep(ctx, commit, attempt)
	if err != nil || !result.ok() {
		return result, err
	}
	if txn.Commit, err = e.gitHead(ctx); err != nil {
		return stepResult{}, err
	}
	return result, e.fixStage("git commit")
}

// failFixes ends the step with cause after putting every file back. If a file cannot be put
// back the step fails as recovery_required instead: it is neither retried nor triaged, a person
// takes over with the originals in backup/.
func (e *Engine) failFixes(dir string, txn *fixTxn, cause stepResult) (stepResult, error) {
	restoreErr, err := e.rollbackFixes(dir, txn)
	if err != nil {
		return stepResult{}, err
	}
	if restoreErr != nil {
		cause.Reason = ReasonRecoveryRequired
		cause.Failures = append(cause.Failures, recoveryMessage(dir, restoreErr))
	}
	return cause, nil
}

// ambiguousCommitMessage says what a person has to do when it is not known whether the commit
// of the transaction was made. The files stay as they are: they may be what the commit holds.
func ambiguousCommitMessage(txn *fixTxn, cause error) string {
	return fmt.Sprintf("cannot tell whether the fix commit was made (%v); the files are left as they are, their originals are in fixes/round-%d/%s; make HEAD %s again or the history contain the commit, then harness resume", cause, txn.Round, fixBackupFolder, txn.Head)
}

// recoveryMessage says what a person has to do after a rollback that did not work.
func recoveryMessage(dir string, restoreErr error) string {
	return fmt.Sprintf("the files could not be put back (%v); the originals are in %s; put them back by hand, then harness resume", restoreErr, filepath.Join(dir, fixBackupFolder))
}

// rollbackFixes puts the files back from the backup and records it. The index needs nothing:
// a commit step that fails unstages what it staged itself. restoreErr is the
// failure to put them back (the transaction then stays in its phase, so a resume tries again);
// err is an error of the harness itself.
func (e *Engine) rollbackFixes(dir string, txn *fixTxn) (restoreErr, err error) {
	if err := e.restoreFixFiles(dir, txn, int64(e.opts.Config.Limits.FixBytes)); err != nil {
		return err, nil
	}
	return nil, e.setFixPhase(dir, txn, fixRolledBack)
}

// recoverFixes is what a resume does with a transaction that did not finish: if the commit was
// made (findFixCommit: this transaction's trailer is in the history since HEAD was recorded) the
// transaction is committed, else the files are put back and the step starts again. If HEAD moved
// and the commit is not in the new history the files stay as they are. A result that is not ok
// is recovery_required.
func (e *Engine) recoverFixes(ctx context.Context, dir string, txn *fixTxn) (stepResult, error) {
	description := "apply_fixes recovery of " + dir
	if txn.Phase == fixCommitting {
		commit, err := e.findFixCommit(ctx, txn)
		if err != nil {
			return failed(description, ReasonRecoveryRequired, ambiguousCommitMessage(txn, err)), nil
		}
		if commit != "" {
			txn.Commit = commit
			return stepResult{}, e.setFixPhase(dir, txn, fixCommitted)
		}
	}
	if err := e.event(rundir.EventWarning, txn.StepID, 0, map[string]any{
		"message": fmt.Sprintf("an unfinished fix list (phase %s) was found: its files are put back and the step starts again", txn.Phase),
	}); err != nil {
		return stepResult{}, err
	}
	// A crash between `git add` and `git commit` leaves the new content staged; the commit step
	// would refuse the files as already staged.
	if txn.Phase == fixCommitting {
		if err := e.unstageFixFiles(ctx, txn); err != nil {
			return failed(description, ReasonRecoveryRequired, "unstage the files of the interrupted commit: "+err.Error()), nil
		}
	}
	restoreErr, err := e.rollbackFixes(dir, txn)
	if err != nil {
		return stepResult{}, err
	}
	if restoreErr != nil {
		return failed(description, ReasonRecoveryRequired, recoveryMessage(dir, restoreErr)), nil
	}
	return stepResult{}, nil
}

// finishFixes is the end of a committed transaction: the follow-up run, if the step has one, is
// started, and then the fix list counts as applied, so the run's pending fixes are cleared when
// this step took them from there. The order matters: the pending fixes are what brings a resume
// back here, so they are not cleared before the follow-up's id is saved in this run's state.
func (e *Engine) finishFixes(ctx context.Context, step runsheet.Step, attempt int, txn *fixTxn, description string) (stepResult, error) {
	err := e.event(rundir.EventFixesApplied, step.ID, attempt, map[string]any{
		"edits": txn.Steps, "files": txn.Changed, "commit": txn.Commit,
	})
	if err != nil {
		return stepResult{}, err
	}
	if step.Then != "" {
		cause, err := e.startFollowup(ctx, step, attempt)
		if err != nil {
			return stepResult{}, err
		}
		if cause != nil {
			return failed(description, ReasonRefused, "start the follow-up run: "+cause.Error()), nil
		}
	}
	if step.Fixes == "" {
		e.state.PendingFixes = ""
	}
	return stepResult{Command: description}, nil
}
