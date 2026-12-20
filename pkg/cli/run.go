package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/engine"
	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// ExitInterrupted is the exit code of a run or resume that was stopped by SIGINT or SIGTERM.
// The run is not finished and can be resumed. Codes 0-3 are the engine's (design.md §13).
const ExitInterrupted = 4

const (
	// followInterval is how often the printer looks for new events.
	followInterval = 200 * time.Millisecond
	// waitNoticeInterval is how long a run may be silent before it says it still waits for a job.
	waitNoticeInterval = 30 * time.Second
)

// RunArgs are the flags and argument of `harness run`.
type RunArgs struct {
	// Sheet is the path of the run sheet.
	Sheet string
	// Config is --config; empty means look for harness.toml.
	Config string
	// Vars are --var values "k=v".
	Vars []string
	// CallerVars are --caller-var values "k=v": variables from a caller that is not the owner of
	// the sheet (harness mcp). The sheet must declare each name in its vars, the value is
	// limited to a plain character set, and a regex gets it quoted. See ParseCallerVars.
	CallerVars []string
	// Model is --model: it replaces model.name of the config for this run.
	Model string
	// DryRun prints the plan and runs nothing.
	DryRun bool
	// Detach starts the run in a background process (see detach) and returns at once.
	Detach bool
	// RunID is the run folder a detaching `run` made for its background process to use; not
	// for people.
	RunID string
	// Parent is the run this one follows up (apply_fixes `then`); not for people.
	Parent string
}

// Run is `harness run`. It returns the exit code of design.md §13; the error is for problems
// that make it exit 1.
func (e Env) Run(ctx context.Context, args RunArgs) (int, error) {
	opts, err := e.runOptions(args)
	if err != nil {
		return 0, err
	}
	if args.DryRun {
		return e.dryRun(opts)
	}
	run, eng, err := e.newRunEngine(opts, args)
	if err != nil {
		return 0, err
	}
	if args.Detach {
		logPath, err := e.detach(run, opts.ConfigPath, args)
		if err != nil {
			return 0, err
		}
		fmt.Fprintf(e.Stdout, "run %s\nfolder %s\nlog %s\nfollow it with: harness tail -f %s\n", run.ID, run.Dir, logPath, run.ID)
		return 0, nil
	}
	return e.drive(ctx, run, false, eng.Run)
}

// Launch starts the run of a sheet in a background process, as `harness run --detach` does, and
// returns the id of the run folder it made and the path of the log of the background process.
// The run is started when Launch returns; it is not finished.
func (e Env) Launch(args RunArgs) (runID, logPath string, err error) {
	args.Detach, args.DryRun = true, false
	opts, err := e.runOptions(args)
	if err != nil {
		return "", "", err
	}
	if opts.Config.Sandbox.Enabled() && rundir.WorkspaceLocked(opts.Config.Workspace.Root) {
		return "", "", errors.New("another harness process uses containers in this workspace (harness/workspace.lock is held); one run at a time")
	}
	run, _, err := e.newRunEngine(opts, args)
	if err != nil {
		return "", "", err
	}
	logPath, err = e.detach(run, opts.ConfigPath, args)
	return run.ID, logPath, err
}

// runOptions loads the config and the sheet of a run and makes the engine's options, without
// making the run folder.
func (e Env) runOptions(args RunArgs) (engine.Options, error) {
	vars, err := ParseVars(args.Vars)
	if err != nil {
		return engine.Options{}, err
	}
	sheetPath, err := filepath.Abs(args.Sheet)
	if err != nil {
		return engine.Options{}, err
	}
	callerVars, err := ParseCallerVars(sheetPath, args.CallerVars)
	if err != nil {
		return engine.Options{}, err
	}
	maps.Copy(vars, callerVars)
	configPath, err := e.findConfig(args.Config, sheetPath)
	if err != nil {
		return engine.Options{}, err
	}
	cfg, err := config.LoadWithWorkspace(configPath, e.Workspace)
	if err != nil {
		return engine.Options{}, err
	}
	if args.Model != "" {
		cfg.Model.Name = args.Model
	}
	sheet, err := runsheet.Load(sheetPath, vars)
	if err != nil {
		return engine.Options{}, err
	}
	client, err := modelClient(cfg)
	if err != nil {
		return engine.Options{}, err
	}
	opts := engine.Options{Config: cfg, Sheet: sheet, SheetPath: sheetPath, ConfigPath: configPath, Vars: vars, LiteralVars: slices.Sorted(maps.Keys(callerVars)), Version: e.Version, Model: client, Parent: args.Parent}
	opts.StartFollowup = e.followupStarter(configPath, args.Model)
	return opts, nil
}

// newRunEngine makes the run folder (or opens the one a detaching parent made) and the engine
// that drives it, after the warnings about the sheet.
func (e Env) newRunEngine(opts engine.Options, args RunArgs) (*rundir.Run, *engine.Engine, error) {
	for _, warning := range Warnings(opts.Config, opts.Sheet) {
		fmt.Fprintln(e.Stderr, "warning: "+warning)
	}
	run, err := openOrCreateRun(opts.Config, args.RunID)
	if err != nil {
		return nil, nil, err
	}
	opts.Run = run
	eng, err := engine.New(opts)
	if err != nil {
		// Nothing was started, so no empty run folder is left behind (the folder of a detached
		// child stays: its log says what went wrong).
		if args.RunID == "" {
			_ = os.RemoveAll(run.Dir)
		}
		return nil, nil, err
	}
	return run, eng, nil
}

// followupStarter returns what the engine calls to start the follow-up run of an apply_fixes
// `then`: the run folder exists, a background `harness run` drives it (the same as `run
// --detach`), so the run that asked is done at once.
func (e Env) followupStarter(configPath, modelName string) func(context.Context, engine.Followup) error {
	return func(ctx context.Context, followup engine.Followup) error {
		_, err := e.Run(ctx, RunArgs{
			Sheet: followup.Sheet, Config: configPath, Model: modelName, Detach: true,
			RunID: followup.Run.ID, Parent: followup.Parent,
		})
		return err
	}
}

// modelClient makes the client of the config's [model]. It does not connect: a run whose model
// is down fails at its first model call, with the error of that call.
func modelClient(cfg *config.Config) (model.Client, error) {
	return model.New(model.Profile{
		API: cfg.Model.API, Endpoint: cfg.Model.Endpoint, Name: cfg.Model.Name, Context: cfg.Model.Context,
		MaxResponseBytes: cfg.Model.MaxResponseBytes,
	})
}

// openOrCreateRun makes a new run folder, or opens the one a detaching parent made (id).
func openOrCreateRun(cfg *config.Config, id string) (*rundir.Run, error) {
	if id != "" {
		return rundir.Open(cfg.Workspace.Root, cfg.Workspace.Deny, id)
	}
	return rundir.Create(cfg.Workspace.Root, cfg.Workspace.Deny)
}

// Warnings are things in the sheet and config that are legal but probably not what the author
// wants.
func Warnings(cfg *config.Config, sheet *runsheet.Sheet) []string {
	var warnings []string
	for _, step := range sheet.Steps {
		if step.Kind == runsheet.KindCommit && cfg.Git.DefaultAuthor {
			warnings = append(warnings, fmt.Sprintf("step %s is a commit and the config has no [git] author: commits use the default author %s", step.ID, cfg.Git.Author))
		}
	}
	return warnings
}

// drive runs the engine and shows its events while it works. The first SIGINT or SIGTERM cancels
// the engine's context: the run keeps its state, so it can be resumed, and a long job that
// was started goes on running. A resume (fromEnd) shows only the events it makes itself.
func (e Env) drive(ctx context.Context, run *rundir.Run, fromEnd bool, start func(context.Context) (engine.Outcome, error)) (int, error) {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(e.Stdout, "run %s\nfolder %s\n", run.ID, run.Dir)
	printer := newEventPrinter(run, e.Stdout, fromEnd)
	engineDone := make(chan struct{})
	printerDone := make(chan struct{})
	go func() {
		defer close(printerDone)
		printer.follow(engineDone)
	}()
	began := time.Now()
	outcome, err := start(ctx)
	close(engineDone)
	<-printerDone

	if err != nil && ctx.Err() != nil {
		fmt.Fprintf(e.Stdout, "interrupted: the run is not finished; continue it with: harness resume %s\n", run.ID)
		return ExitInterrupted, nil
	}
	if err != nil {
		return 0, err
	}
	fmt.Fprintln(e.Stdout, summary(run, outcome, time.Since(began)))
	switch {
	case outcome.Reason == engine.ReasonAwaitingVerdict:
		if state, err := run.LoadState(); err == nil && state.JudgeWait != nil {
			fmt.Fprintf(e.Stdout, "waiting for a verdict in %s\nread %s, then hand in the verdict with: harness verdict %s pass|fail [--fixes fixes.json]\nand continue with: harness resume %s\n",
				state.JudgeWait.VerdictDir, filepath.Join(state.JudgeWait.Dir, "request.md"), run.ID, run.ID)
		}
	case outcome.Status != rundir.StatusDone:
		fmt.Fprintf(e.Stdout, "after fixing the cause, continue with: harness resume %s\n", run.ID)
	}
	return outcome.ExitCode(), nil
}

// summary is the last line of a run: status, exit code, why it ended and where to read more.
func summary(run *rundir.Run, outcome engine.Outcome, took time.Duration) string {
	line := fmt.Sprintf("result: %s, exit code %d, took %s", outcome.Status, outcome.ExitCode(), took.Round(time.Millisecond))
	if outcome.Reason != "" {
		line += ", reason " + outcome.Reason
	}
	if outcome.Incident != "" {
		line += ", incident " + outcome.Incident
	}
	if outcome.Followup != "" {
		line += ", follow-up run " + outcome.Followup
	}
	report := run.Path("report.md")
	if _, err := os.Stat(report); err == nil {
		line += ", report " + report
	}
	return line
}

// follow prints new events until the run ended or stop is closed, then once more. While no
// event comes it tells every waitNoticeInterval that a job is still awaited.
func (p *eventPrinter) follow(stop <-chan struct{}) {
	ticker := time.NewTicker(followInterval)
	defer ticker.Stop()
	lastOutput := time.Now()
	for !p.ended {
		select {
		case <-stop:
			_ = p.print()
			return
		case <-ticker.C:
		}
		before := p.offset
		_ = p.print()
		now := time.Now()
		switch {
		case p.offset != before:
			lastOutput = now
		case now.Sub(lastOutput) >= waitNoticeInterval:
			if notice := waitNotice(p.run, now); notice != "" {
				fmt.Fprintln(p.out, notice)
				lastOutput = now
			}
		}
	}
}

// waitNotice says which job the run waits for and for how long; "" when it waits for none.
func waitNotice(run *rundir.Run, now time.Time) string {
	state, err := run.LoadState()
	if err != nil || state.Job == nil {
		return ""
	}
	elapsed := now.Sub(state.Job.StartedAt).Round(time.Second)
	return fmt.Sprintf("%s [%s] waiting for the job (pid %d, running for %s)", now.Format(time.TimeOnly), state.Job.StepID, state.Job.PID, elapsed)
}
