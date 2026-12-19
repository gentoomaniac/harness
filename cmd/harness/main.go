// Command harness runs scripted run sheets with a small local LLM as the executor.
package main

import (
	"github.com/alecthomas/kong"

	gocli "github.com/gentoomaniac/local-harness/pkg/cli"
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
	ctx.Exit(0)
}
