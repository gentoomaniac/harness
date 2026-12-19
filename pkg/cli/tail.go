package cli

import (
	"context"
	"os/signal"
	"syscall"
)

// Tail is `harness tail`: it prints the events of a run (the latest when id is empty) as
// readable lines. With follow it goes on until the run ends or the user interrupts it.
func (e Env) Tail(ctx context.Context, id string, follow bool) error {
	run, err := e.openRun(id)
	if err != nil {
		return err
	}
	printer := newEventPrinter(run, e.Stdout, false)
	if err := printer.print(); err != nil {
		return err
	}
	if follow && !printer.ended {
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		printer.follow(ctx.Done())
	}
	return nil
}
