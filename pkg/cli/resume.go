package cli

import (
	"context"
	"fmt"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/engine"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// ResumeArgs are the flags and argument of `harness resume`.
type ResumeArgs struct {
	RunID string
	// Config is --config; empty means look for harness.toml.
	Config string
	// Model must be the --model the run started with, if it had one: it is part of the config
	// the engine compares.
	Model string
	// Detach continues the run in a background process and returns at once.
	Detach bool
}

// Resume is `harness resume`: it continues a run that was interrupted, stopped or escalated,
// with the sheet path and variables the run recorded. The engine refuses a finished run, a
// changed sheet or config, and a run another process drives.
func (e Env) Resume(ctx context.Context, args ResumeArgs) (int, error) {
	run, eng, configPath, err := e.resumeEngine(ctx, args)
	if err != nil {
		return 0, err
	}
	if args.Detach {
		logPath, err := e.detachResume(run, configPath, args)
		if err != nil {
			return 0, err
		}
		fmt.Fprintf(e.Stdout, "run %s\nfolder %s\nlog %s\nfollow it with: harness tail -f %s\n", run.ID, run.Dir, logPath, run.ID)
		return 0, nil
	}
	return e.drive(ctx, run, true, eng.Resume)
}

// LaunchResume continues a run in a background process, as `harness resume --detach` does, and
// returns the path of the log of the background process.
func (e Env) LaunchResume(args ResumeArgs) (logPath string, err error) {
	run, _, configPath, err := e.resumeEngine(context.Background(), args)
	if err != nil {
		return "", err
	}
	return e.detachResume(run, configPath, args)
}

// resumeEngine opens the run, removes the containers an earlier process of it left (before any
// refusal below, as Resume does), checks that it can be resumed (not finished, nothing changed
// since it started) and makes the engine that would.
func (e Env) resumeEngine(ctx context.Context, args ResumeArgs) (*rundir.Run, *engine.Engine, string, error) {
	configPath, err := e.findConfig(args.Config, "")
	if err != nil {
		return nil, nil, "", err
	}
	cfg, err := config.LoadWithWorkspace(configPath, e.Workspace)
	if err != nil {
		return nil, nil, "", err
	}
	if args.Model != "" {
		cfg.Model.Name = args.Model
	}
	run, err := rundir.Open(cfg.Workspace.Root, cfg.Workspace.Deny, args.RunID)
	if err != nil {
		return nil, nil, "", err
	}
	// The sheet is not read yet: it may be what refuses the resume.
	earlier, err := engine.New(engine.Options{Config: cfg, Sheet: &runsheet.Sheet{}, Run: run})
	if err != nil {
		return nil, nil, "", err
	}
	if err := earlier.ReconcileContainers(ctx); err != nil {
		return nil, nil, "", err
	}
	state, err := run.LoadState()
	if err != nil {
		return nil, nil, "", err
	}
	if state.Status.Finished() {
		return nil, nil, "", fmt.Errorf("run %s is %s and cannot be resumed; start a new run", run.ID, state.Status)
	}
	sheet, err := runsheet.Load(state.SheetPath, state.Vars)
	if err != nil {
		return nil, nil, "", err
	}
	client, err := modelClient(cfg)
	if err != nil {
		return nil, nil, "", err
	}
	eng, err := engine.New(engine.Options{Config: cfg, Sheet: sheet, SheetPath: state.SheetPath, ConfigPath: configPath, Run: run, StartFollowup: e.followupStarter(configPath, args.Model), Version: e.Version, Model: client})
	if err != nil {
		return nil, nil, "", err
	}
	if err := eng.CheckResume(); err != nil {
		return nil, nil, "", err
	}
	return run, eng, configPath, nil
}
