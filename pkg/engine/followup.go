package engine

import (
	"context"
	"fmt"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// loadFollowupSheet returns the path of the sheet a `then` names, checked: inside the workspace
// (the guard), and a sheet that loads.
func (e *Engine) loadFollowupSheet(step runsheet.Step) (string, error) {
	path, err := e.guard.ResolveFrom(e.workDir, step.Then)
	if err != nil {
		return "", err
	}
	if _, err := runsheet.Load(path, nil); err != nil {
		return "", err
	}
	return path, nil
}

// startFollowup starts the run a `then` names, once. The new run's folder is made and its id
// saved in this run's state before the run starts, so a crash in between is repaired on resume:
// the id is there, the folder has no state yet, and the follow-up is started again. The
// follow-up's own state names this run as its parent (Options.Parent). This run ends done with
// the id in its outcome.
func (e *Engine) startFollowup(ctx context.Context, step runsheet.Step, attempt int) error {
	sheet, err := e.loadFollowupSheet(step)
	if err != nil {
		return err
	}
	var child *rundir.Run
	if e.state.Followup == "" {
		if child, err = rundir.Create(e.opts.Config.Workspace.Root, e.opts.Config.Workspace.Deny); err != nil {
			return err
		}
		e.state.Followup = child.ID
		if err := e.save(); err != nil {
			return err
		}
	} else if child, err = e.openRun(e.state.Followup); err != nil {
		return err
	}
	if child.HasState() {
		return nil // started before the crash
	}
	if err := e.opts.StartFollowup(ctx, Followup{Sheet: sheet, Run: child, Parent: e.run.ID}); err != nil {
		return fmt.Errorf("run %s: %w", child.ID, err)
	}
	return e.event(rundir.EventFollowup, step.ID, attempt, map[string]any{"run": child.ID, "sheet": sheet})
}
