package logging

import (
	"io"
	"log"
	"os"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
)

type LoggingConfig struct {
	Verbosity int  `name:"verbose" short:"v" help:"Log debug output to stderr." type:"counter"`
	Quiet     bool `short:"q" help:"Do not run upgrades." default:"false" negatable:""`
	Json      bool `name:"log-json" help:"Log as json" default:"false" negatable:""`
	Debug     bool `help:"shortcut for -vvvv" default:"false" negatable:""`
}

func Setup(config *LoggingConfig) {
	if !config.Quiet {
		if config.Debug || config.Verbosity > 0 {
			zerolog.SetGlobalLevel(zerolog.DebugLevel)
		} else {
			zerolog.SetGlobalLevel(zerolog.Level(int(zerolog.ErrorLevel) - config.Verbosity))
		}

		if !config.Json {
			zlog.Logger = zlog.Output(zerolog.ConsoleWriter{Out: os.Stderr})
		}
	} else {
		zerolog.SetGlobalLevel(zerolog.Disabled)
		log.SetFlags(0)
		log.SetOutput(io.Discard)
	}
}
