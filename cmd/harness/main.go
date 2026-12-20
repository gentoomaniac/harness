// Command harness runs scripted run sheets with a small local LLM as the executor.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/alecthomas/kong"

	gocli "github.com/gentoomaniac/harness/pkg/cli"
	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/logging"
	"github.com/gentoomaniac/harness/pkg/mcpserver"
)

var (
	version = "unknown"
	commit  = "unknown"
	binName = "unknown"
	builtBy = "unknown"
	date    = "unknown"
)

// app is the command line: the global flags and the commands.
type app struct {
	logging.LoggingConfig

	Workspace string            `help:"Workspace root; replaces workspace.root of harness.toml (and stands in for it when there is no harness.toml)." type:"path"`
	Version   gocli.VersionFlag `short:"V" help:"Display version."`

	Run     runCmd     `cmd:"" help:"Run a run sheet."`
	Resume  resumeCmd  `cmd:"" help:"Continue an interrupted, stopped or escalated run."`
	Verdict verdictCmd `cmd:"" help:"Hand in the verdict for the judge round a run waits for."`
	Status  statusCmd  `cmd:"" help:"Show where a run stands, on one screen."`
	Tail    tailCmd    `cmd:"" help:"Print the events of a run as readable lines."`
	Report  reportCmd  `cmd:"" help:"Write report.md of a run (steps, failures caught, tokens, time) and print it."`
	Runs    runsCmd    `cmd:"" help:"List the runs of the workspace, newest first."`
	MCP     mcpCmd     `cmd:"" name:"mcp" help:"Serve the harness to an MCP client over stdin and stdout."`
	Sandbox sandboxCmd `cmd:"" help:"Check, build and clean up the podman sandbox that commands run in."`

	// Job is the wrapper that execx.StartJob runs around a detached command; not for people.
	Job jobCmd `cmd:"" name:"_job" hidden:"" help:"Internal: run a detached job and record its exit code."`
}

// env is the shared environment of the commands, made from the global flags.
func (a *app) env() gocli.Env {
	return gocli.Env{Workspace: a.Workspace, Version: version, Stdout: os.Stdout, Stderr: os.Stderr}
}

// exit ends the process with the command's exit code; an error ends it with 1 and its message.
func exit(ctx *kong.Context, code int, err error) error {
	if err != nil {
		return err
	}
	if code != 0 {
		ctx.Exit(code)
	}
	return nil
}

type runCmd struct {
	Sheet     string   `arg:"" help:"Run sheet (YAML)." type:"path"`
	Config    string   `help:"Config file; default: harness.toml in the current directory, next to the sheet, or in --workspace." type:"path"`
	Var       []string `help:"Set a run sheet variable, name=value; repeatable." placeholder:"NAME=VALUE"`
	CallerVar []string `name:"caller-var" help:"Like --var, for a caller that is not the owner (harness mcp): the sheet must declare the name, the value is plain text, and regexes take it literally." placeholder:"NAME=VALUE"`
	Model     string   `help:"Model name for this run, replacing [model] name."`
	DryRun    bool     `help:"Print what the sheet would do and run nothing; no run folder is made."`
	Detach    bool     `help:"Run in the background: print the run id and return at once; output goes to <run>/harness-<n>.log."`
	RunID     string   `name:"run-id" hidden:"" help:"Internal: the run folder a --detach parent made."`
	Parent    string   `name:"parent" hidden:"" help:"Internal: the run this one is the follow-up of."`
}

func (c *runCmd) Run(ctx *kong.Context, a *app) error {
	code, err := a.env().Run(context.Background(), gocli.RunArgs{
		Sheet: c.Sheet, Config: c.Config, Vars: c.Var, CallerVars: c.CallerVar, Model: c.Model, DryRun: c.DryRun, Detach: c.Detach, RunID: c.RunID, Parent: c.Parent,
	})
	return exit(ctx, code, err)
}

type resumeCmd struct {
	RunID  string `arg:"" name:"run-id" help:"Run id (harness runs lists them)."`
	Config string `help:"Config file; default: harness.toml in the current directory or in --workspace." type:"path"`
	Model  string `help:"The --model the run started with, if it had one."`
	Detach bool   `help:"Continue in the background: return at once; output goes to <run>/harness-<n>.log."`
}

func (c *resumeCmd) Run(ctx *kong.Context, a *app) error {
	code, err := a.env().Resume(context.Background(), gocli.ResumeArgs{RunID: c.RunID, Config: c.Config, Model: c.Model, Detach: c.Detach})
	return exit(ctx, code, err)
}

type verdictCmd struct {
	RunID  string `arg:"" name:"run-id" help:"Run id of the run that waits for a verdict."`
	Result string `arg:"" enum:"pass,fail" help:"pass (APPROVED) or fail (CHANGES REQUIRED)."`
	Round  int    `help:"The judge round this verdict is for (status shows it); refused if the run waits for another. Default: not checked."`
	Fixes  string `help:"fixes.json for a fail, or - for standard input; format: docs/runsheet.md." type:"path" placeholder:"FILE"`
	Reason string `help:"Why, written under the verdict word in verdict.md."`
	Config string `help:"Config file; default: harness.toml in the current directory or in --workspace." type:"path"`
}

func (c *verdictCmd) Run(a *app) error {
	return a.env().Verdict(gocli.VerdictArgs{RunID: c.RunID, Round: c.Round, Approved: c.Result == "pass", Fixes: c.Fixes, Reason: c.Reason, Config: c.Config})
}

type statusCmd struct {
	RunID string `arg:"" optional:"" name:"run-id" help:"Run id; default: the latest run."`
	JSON  bool   `name:"json" help:"Print the status as JSON for scripts (fields: docs/usage.md)."`
}

func (c *statusCmd) Run(a *app) error { return a.env().Status(c.RunID, c.JSON) }

type reportCmd struct {
	RunID string `arg:"" optional:"" name:"run-id" help:"Run id; default: the latest run."`
	JSON  bool   `name:"json" help:"Print the report as JSON instead of Markdown (report.md is written either way)."`
}

func (c *reportCmd) Run(a *app) error { return a.env().Report(c.RunID, c.JSON) }

type tailCmd struct {
	RunID  string `arg:"" optional:"" name:"run-id" help:"Run id; default: the latest run."`
	Follow bool   `short:"f" help:"Keep printing new events until the run ends (Ctrl-C stops)."`
}

func (c *tailCmd) Run(a *app) error {
	return a.env().Tail(context.Background(), c.RunID, c.Follow)
}

type runsCmd struct{}

func (c *runsCmd) Run(a *app) error { return a.env().Runs() }

type mcpCmd struct{}

// Run serves until the client closes stdin or the process gets SIGINT or SIGTERM.
func (c *mcpCmd) Run(a *app) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return mcpserver.Serve(ctx, a.env())
}

// sandboxCmd groups the commands that look after the sandbox (design.md section 14).
type sandboxCmd struct {
	Check sandboxCheckCmd `cmd:"" help:"Show what podman and this machine offer, the images, and what each step of a sheet would get."`
	Build sandboxBuildCmd `cmd:"" help:"Build the base image, or the project's [sandbox] containerfile (downloads what it needs)."`
	Clean sandboxCleanCmd `cmd:"" help:"Remove the containers that runs of this workspace left behind, by the ids their state recorded."`
}

type sandboxCheckCmd struct {
	Sheet  string `arg:"" optional:"" help:"Run sheet to summarise, step by step." type:"path"`
	Config string `help:"Config file; default: harness.toml in the current directory, next to the sheet, or in --workspace." type:"path"`
}

func (c *sandboxCheckCmd) Run(ctx *kong.Context, a *app) error {
	code, err := a.env().SandboxCheck(context.Background(), gocli.SandboxArgs{Config: c.Config, Sheet: c.Sheet})
	return exit(ctx, code, err)
}

type sandboxBuildCmd struct {
	Config string `help:"Config file; default: harness.toml in the current directory or in --workspace." type:"path"`
	Base   bool   `help:"Build the base image even when the config names a containerfile."`
}

func (c *sandboxBuildCmd) Run(ctx *kong.Context, a *app) error {
	code, err := a.env().SandboxBuild(context.Background(), gocli.SandboxArgs{Config: c.Config, Base: c.Base})
	return exit(ctx, code, err)
}

type sandboxCleanCmd struct {
	Config string `help:"Config file; default: harness.toml in the current directory or in --workspace." type:"path"`
}

func (c *sandboxCleanCmd) Run(ctx *kong.Context, a *app) error {
	code, err := a.env().SandboxClean(context.Background(), gocli.SandboxArgs{Config: c.Config})
	return exit(ctx, code, err)
}

type jobCmd struct {
	Args []string `arg:"" passthrough:"" help:"--exit-file <path> -- <command> [args...]"`
}

// Run exits with the job's own exit code, which is also in its exit file.
func (c *jobCmd) Run(ctx *kong.Context) error {
	ctx.Exit(execx.RunJobWrapper(c.Args))
	return nil
}

func main() {
	var cli app
	ctx := kong.Parse(&cli, kong.UsageOnError(), kong.Bind(&cli), kong.Vars{
		"version": version,
		"commit":  commit,
		"binName": binName,
		"builtBy": builtBy,
		"date":    date,
	})
	logging.Setup(&cli.LoggingConfig)
	ctx.FatalIfErrorf(ctx.Run())
	ctx.Exit(0)
}
