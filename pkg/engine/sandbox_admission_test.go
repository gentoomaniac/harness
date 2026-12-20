package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/sandbox"
	"github.com/gentoomaniac/harness/pkg/sandbox/sandboxtest"
)

// boxedResume is an engine that resumes run with the config and labels of ws.boxed.
func (w *workspace) boxedResume(run *rundir.Run, sheet string) *Engine {
	return w.engineOn(run, sheet, func(o *Options) {
		o.ConfigPath = filepath.Join(w.root, "harness.toml")
		o.SandboxLabels = []string{sandboxtest.TestLabel}
	})
}

func TestSandboxRefusesAWorkspaceAnotherProcessUses(t *testing.T) {
	ws := sandboxWorkspace(t)
	held, err := rundir.LockWorkspace(ws.root, 0)
	if err != nil {
		t.Fatal(err)
	}
	engine, run := ws.boxed(boxedSheet)
	if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "uses containers in this workspace") {
		t.Errorf("Run = %v, want a refusal while the workspace lock is held", err)
	}
	if run.HasState() {
		t.Error("a refused run saved a state")
	}
	held.Unlock()
	ws.script(`true`)
	engine, _ = ws.boxed(boxedSheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Errorf("the run after the lock was released: %+v", outcome)
	}
	if rundir.WorkspaceLocked(ws.root) {
		t.Error("the workspace lock outlived the run")
	}
}

func TestSandboxRefusesToStartWhileAContainerOfAnotherRunStillRuns(t *testing.T) {
	ws := sandboxWorkspace(t)
	image, _ := sandboxtest.Require(t)
	client := sandbox.NewClient()
	ctx := context.Background()
	id, err := client.Create(ctx, []string{"--pull", "never", "--name", "harness-test-admission", "--label", sandboxtest.TestLabel, "--init", image, "sleep", "300"})
	if err != nil {
		t.Fatal(err)
	}
	sandboxtest.RemoveOnCleanup(t, id)
	if err := client.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	ws.script(`true`)
	engine, _ := ws.boxed(boxedSheet)
	if err := rundir.AddActive(ws.root, rundir.ActiveContainer{Run: "someone-else", ID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Run(ctx); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("Run = %v, want a refusal while that container runs", err)
	}
	if err := client.Stop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	engine, _ = ws.boxed(boxedSheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("Run after the container stopped: %+v", outcome)
	}
	if active, _ := rundir.ReadActive(ws.root); len(active) != 0 {
		t.Errorf("the stopped container is still listed: %v", active)
	}
}

// A container podman cannot be asked about counts as running.
func TestSandboxFailsClosedWhenPodmanCannotSayWhetherAContainerRuns(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Sandbox = config.Sandbox{Mode: config.SandboxOn, Image: "localhost/x:1", Network: config.NetworkNone}
	podman := &fakePodman{}
	engine, run := ws.engine(boxedSheet, func(o *Options) { o.SandboxRunner = podman })
	if err := rundir.AddActive(ws.root, rundir.ActiveContainer{Run: "someone-else", ID: strings.Repeat("c", 64)}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot say whether") {
		t.Errorf("Run = %v, want a refusal", err)
	}
	if run.HasState() || len(podman.calls) != 1 {
		t.Errorf("state %v, podman calls %v: nothing but the question should have happened", run.HasState(), podman.calls)
	}
}

// The list names the container before `podman start` and is empty again once the outcome is saved.
func TestSandboxActiveListIsWrittenBeforeStartAndClearedAfterTheOutcome(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`sleep 1`)
	engine, run := ws.boxed(boxedSheet)
	crash := errors.New("crash")
	engine.hooks.afterContainerPhase = func(phase sandbox.Phase) error {
		if phase != sandbox.PhaseReleasing {
			return nil
		}
		active, err := rundir.ReadActive(ws.root)
		if err != nil || len(active) != 1 || active[0].Run != run.ID || active[0].ID != loadState(t, run).Sandbox.Container.ID {
			t.Errorf("active = %v, %v before the container is started", active, err)
		}
		return crash
	}
	if _, err := engine.Run(context.Background()); !errors.Is(err, crash) {
		t.Fatalf("Run = %v", err)
	}
	if outcome, err := ws.boxedResume(run, boxedSheet).Resume(context.Background()); err != nil || outcome.Status != rundir.StatusDone {
		t.Fatalf("Resume = %+v, %v", outcome, err)
	}
	if active, _ := rundir.ReadActive(ws.root); len(active) != 0 {
		t.Errorf("active = %v after the outcome was saved", active)
	}
}

// Whatever refuses a resume, the container an earlier process left running is gone first.
func TestSandboxResumeRemovesALeftoverContainerBeforeItRefuses(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`sleep 300`)
	engine, run := ws.boxed(boxedSheet)
	crash := errors.New("crash")
	engine.hooks.afterContainerPhase = func(phase sandbox.Phase) error {
		if phase == sandbox.PhaseRunning {
			return crash
		}
		return nil
	}
	if _, err := engine.Run(context.Background()); !errors.Is(err, crash) {
		t.Fatalf("Run = %v", err)
	}
	left := loadState(t, run).Sandbox.Container
	if left == nil || left.ID == "" {
		t.Fatalf("the state records %+v", left)
	}
	changed := strings.Replace(boxedSheet, "name: boxed", "name: changed", 1)
	if _, err := ws.boxedResume(run, changed).Resume(context.Background()); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("Resume = %v, want the refusal for the changed sheet", err)
	}
	if _, err := sandbox.NewClient().Inspect(context.Background(), left.ID); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("the leftover container survived the refused resume: %v", err)
	}
	if state := loadState(t, run); state.Sandbox.Container != nil {
		t.Errorf("the state still records %+v", state.Sandbox.Container)
	}
	if active, _ := rundir.ReadActive(ws.root); len(active) != 0 {
		t.Errorf("active = %v", active)
	}
}

// A caller that may refuse a resume before Resume (the command line reading the sheet) removes
// the leftover container first with ReconcileContainers alone.
func TestSandboxReconcileContainersRemovesALeftoverContainer(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`sleep 300`)
	engine, run := ws.boxed(boxedSheet)
	crash := errors.New("crash")
	engine.hooks.afterContainerPhase = func(phase sandbox.Phase) error {
		if phase == sandbox.PhaseRunning {
			return crash
		}
		return nil
	}
	if _, err := engine.Run(context.Background()); !errors.Is(err, crash) {
		t.Fatalf("Run = %v", err)
	}
	left := loadState(t, run).Sandbox.Container
	if left == nil || left.ID == "" {
		t.Fatalf("the state records %+v", left)
	}
	if err := ws.boxedResume(run, boxedSheet).ReconcileContainers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.NewClient().Inspect(context.Background(), left.ID); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("the leftover container survived: %v", err)
	}
	if state := loadState(t, run); state.Sandbox.Container != nil || state.Status.Finished() {
		t.Errorf("state = %+v, want the container forgotten and the run not finished", state)
	}
}

// A run that used containers and is resumed after the sandbox was turned off still has its
// containers cleaned up: what the run recorded decides, not the setting now.
func TestSandboxReconcileContainersCleansUpAfterTheSandboxWasTurnedOff(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`sleep 300`)
	engine, run := ws.boxed(boxedSheet)
	crash := errors.New("crash")
	engine.hooks.afterContainerPhase = func(phase sandbox.Phase) error {
		if phase == sandbox.PhaseRunning {
			return crash
		}
		return nil
	}
	if _, err := engine.Run(context.Background()); !errors.Is(err, crash) {
		t.Fatalf("Run = %v", err)
	}
	left := loadState(t, run).Sandbox.Container
	if left == nil || left.ID == "" {
		t.Fatalf("the state records %+v", left)
	}
	off := ws.boxedResume(run, boxedSheet)
	off.opts.Config.Sandbox.Mode = config.SandboxOff
	if err := off.ReconcileContainers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.NewClient().Inspect(context.Background(), left.ID); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("the leftover container survived a resume with the sandbox off: %v", err)
	}
}

// Resume with the sandbox turned off still cleans up the run's container, under the workspace
// lock: a lock another process holds makes it refuse instead of touching active.json.
func TestSandboxResumeWithTheSandboxOffTakesTheWorkspaceLock(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`sleep 300`)
	engine, run := ws.boxed(boxedSheet)
	crash := errors.New("crash")
	engine.hooks.afterContainerPhase = func(phase sandbox.Phase) error {
		if phase == sandbox.PhaseRunning {
			return crash
		}
		return nil
	}
	if _, err := engine.Run(context.Background()); !errors.Is(err, crash) {
		t.Fatalf("Run = %v", err)
	}
	left := loadState(t, run).Sandbox.Container
	held, err := rundir.LockWorkspace(ws.root, 0)
	if err != nil {
		t.Fatal(err)
	}
	off := ws.boxedResume(run, boxedSheet)
	off.opts.Config.Sandbox.Mode = config.SandboxOff
	if _, err := off.Resume(context.Background()); err == nil {
		t.Fatal("Resume ran while another process held the workspace lock")
	}
	if _, err := sandbox.NewClient().Inspect(context.Background(), left.ID); err != nil {
		t.Fatalf("Resume touched the container without the workspace lock: %v", err)
	}
	held.Unlock()
	off = ws.boxedResume(run, boxedSheet)
	off.opts.Config.Sandbox.Mode = config.SandboxOff
	_, _ = off.Resume(context.Background()) // refused for the config change, after the reconcile
	if _, err := sandbox.NewClient().Inspect(context.Background(), left.ID); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("the leftover container survived a resume with the sandbox off: %v", err)
	}
}
