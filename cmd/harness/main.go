// Command harness runs scripted run sheets with a small local LLM as the executor.
package main

import (
	"github.com/alecthomas/kong"

	gocli "github.com/gentoomaniac/local-harness/pkg/cli"
	"github.com/gentoomaniac/local-harness/pkg/execx"
	"github.com/gentoomaniac/local-harness/pkg/logging"
)

var (
	version = "unknown"
	commit  = "unknown"
	binName = "unknown"
	builtBy = "unknown"
	date    = "unknown"
)

var cli struct {
	logging.LoggingConfig

	Version gocli.VersionFlag `short:"V" help:"Display version."`

	// Job is the wrapper that execx.StartJob runs around a detached command; not for people.
	Job jobCmd `cmd:"" name:"_job" hidden:"" help:"Internal: run a detached job and record its exit code."`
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
	ctx := kong.Parse(&cli, kong.UsageOnError(), kong.Vars{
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
