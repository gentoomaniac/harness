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
// the id is there, the folder has no state yet, and the follow-up is started again (a start
// that died before it wrote its state is just launched again). The follow-up's own state names
// this run as its parent (Options.Parent). This run ends done with the id in its outcome.
// cause is why the follow-up could not be started, which fails the step; err is an error of
// the harness itself.
func (e *Engine) startFollowup(ctx context.Context, step runsheet.Step, attempt int) (cause, err error) {
	sheet, err := e.loadFollowupSheet(step)
	if err != nil {
		return err, nil
	}
	var child *rundir.Run
	if e.state.Followup == "" {
		if child, err = rundir.Create(e.opts.Config.Workspace.Root, e.opts.Config.Workspace.Deny); err != nil {
			return err, nil
		}
		e.state.Followup = child.ID
		if err := e.save(); err != nil {
			return nil, err
		}
		if err := e.fixStage("followup recorded"); err != nil {
			return nil, err
		}
	} else if child, err = e.openRun(e.state.Followup); err != nil {
		return err, nil
	}
	if child.HasState() {
		return nil, nil // started before the crash
	}
	// The follow-up run takes the workspace lock for itself, and its starter waits for it to
	// have started, so this run lets go of the lock first; no container of this run is running.
	e.releaseWorkspace()
	if err := e.opts.StartFollowup(ctx, Followup{Sheet: sheet, Run: child, Parent: e.run.ID}); err != nil {
		if lockErr := e.retakeWorkspace(); lockErr != nil {
			return nil, fmt.Errorf("the follow-up run %s could not be started (%v), and another run took the workspace in the gap before this run could take it back: %w", child.ID, err, lockErr)
		}
		return fmt.Errorf("run %s: %w", child.ID, err), nil
	}
	if err := e.fixStage("followup started"); err != nil {
		return nil, err
	}
	return nil, e.event(rundir.EventFollowup, step.ID, attempt, map[string]any{"run": child.ID, "sheet": sheet})
}
