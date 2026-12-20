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
}

// Resume is `harness resume`: it continues a run that was interrupted, stopped or escalated,
// with the sheet path and variables the run recorded. The engine refuses a finished run, a
// changed sheet or config, and a run another process drives.
func (e Env) Resume(ctx context.Context, args ResumeArgs) (int, error) {
	configPath, err := e.findConfig(args.Config, "")
	if err != nil {
		return 0, err
	}
	cfg, err := config.LoadWithWorkspace(configPath, e.Workspace)
	if err != nil {
		return 0, err
	}
	if args.Model != "" {
		cfg.Model.Name = args.Model
	}
	run, err := rundir.Open(cfg.Workspace.Root, cfg.Workspace.Deny, args.RunID)
	if err != nil {
		return 0, err
	}
	state, err := run.LoadState()
	if err != nil {
		return 0, err
	}
	if state.Status.Finished() {
		return 0, fmt.Errorf("run %s is %s and cannot be resumed; start a new run", run.ID, state.Status)
	}
	sheet, err := runsheet.Load(state.SheetPath, state.Vars)
	if err != nil {
		return 0, err
	}
	client, err := modelClient(cfg)
	if err != nil {
		return 0, err
	}
	eng, err := engine.New(engine.Options{Config: cfg, Sheet: sheet, SheetPath: state.SheetPath, ConfigPath: configPath, Run: run, StartFollowup: e.followupStarter(configPath, args.Model), Version: e.Version, Model: client})
	if err != nil {
		return 0, err
	}
	return e.drive(ctx, run, true, eng.Resume)
}
