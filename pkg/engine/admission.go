package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/sandbox"
)

// Admission (design.md §14): with the sandbox on, one run at a time uses containers in a
// workspace, and no run starts while a container of another run may still be running. The first
// is harness/workspace.lock, held for the whole run; the second is harness/active.json, which
// lists every container that may still run: written before `podman start`, removed once its
// outcome is saved. A crashed harness leaves the entry behind, and podman is asked about it.

// notRunning are the statuses of a container that has no process (or never had one).
var notRunning = map[string]bool{"created": true, "initialized": true, "configured": true, "exited": true, "stopped": true, "dead": true}

// takeWorkspace takes the workspace lock for this run; without the sandbox there is none.
func (e *Engine) takeWorkspace() error {
	if !e.sandboxOn() {
		return nil
	}
	return e.lockWorkspace()
}

// lockWorkspace takes the workspace lock whatever the sandbox setting is now: cleaning up the
// containers a run recorded needs it even when the sandbox has been turned off since.
func (e *Engine) lockWorkspace() error {
	lock, err := rundir.LockWorkspace(e.opts.Config.Workspace.Root, 0)
	if err != nil {
		return fmt.Errorf("sandbox_unavailable: %w", err)
	}
	e.workspaceLock = lock
	return nil
}

// admitOtherRuns refuses to go on while a container of another run may still be running. A
// container podman cannot be asked about counts as running: a refusal costs a retry, an
// overlap with a plain container costs the isolation. Entries of containers that are gone or
// stopped are dropped from the list; entries of this run are left to reconcileOwnContainers.
func (e *Engine) admitOtherRuns(ctx context.Context) error {
	if !e.sandboxOn() {
		return nil
	}
	root := e.opts.Config.Workspace.Root
	active, err := rundir.ReadActive(root)
	if err != nil {
		return fmt.Errorf("sandbox_unavailable: %w", err)
	}
	var kept []rundir.ActiveContainer
	for _, entry := range active {
		if entry.Run == e.run.ID {
			kept = append(kept, entry)
			continue
		}
		container, err := e.sandboxClient().Inspect(ctx, entry.ID)
		switch {
		case errors.Is(err, sandbox.ErrNotFound):
			continue
		case err != nil:
			return fmt.Errorf("sandbox_unavailable: podman cannot say whether container %.12s of run %s still runs (%v); not starting while that is unknown", entry.ID, entry.Run, err)
		case !notRunning[container.Status]:
			return fmt.Errorf("sandbox_unavailable: container %.12s of run %s is still %s in this workspace; resume or wait for that run (`harness sandbox clean` removes what a dead run left)", entry.ID, entry.Run, container.Status)
		}
	}
	return rundir.WriteActive(root, kept)
}

// reconcileOwnContainers removes what an earlier process of this run left: the container its
// state records, and any other container the active list names for it. Resume does this before
// anything else, so that no refusal, triage or escalation leaves a container running.
func (e *Engine) reconcileOwnContainers(ctx context.Context) error {
	// What the run recorded decides, not the sandbox setting now: a run that used containers
	// and was resumed after the sandbox was turned off still has them to clean up.
	if e.state.Sandbox == nil {
		return nil
	}
	if err := e.repairJournal(); err != nil {
		return err
	}
	if err := e.abandonLeftover(ctx); err != nil {
		return err
	}
	root := e.opts.Config.Workspace.Root
	active, err := rundir.ReadActive(root)
	if err != nil {
		return fmt.Errorf("sandbox_unavailable: %w", err)
	}
	for _, entry := range active {
		if entry.Run != e.run.ID {
			continue
		}
		if _, err := e.lifecycle().Abandon(ctx, sandbox.Attempt{ID: entry.ID, Phase: sandbox.PhaseRunning}); err != nil {
			return unavailable("a container of this run (%.12s) could not be cleaned up: %v", entry.ID, err)
		}
		if err := rundir.RemoveActive(root, entry.ID); err != nil {
			return err
		}
	}
	return nil
}

// releaseWorkspace lets go of the workspace lock, for a follow-up run that takes it for itself,
// and retakeWorkspace takes it back when that run could not be started.
func (e *Engine) releaseWorkspace() { e.workspaceLock.Unlock() }

func (e *Engine) retakeWorkspace() error {
	if e.workspaceLock == nil {
		return nil
	}
	return e.workspaceLock.Relock()
}
