package cli

import (
	"fmt"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

// Runs is `harness runs`: one line per run, newest first.
func (e Env) Runs() error {
	root, deny, err := e.workspace("")
	if err != nil {
		return err
	}
	ids, err := rundir.List(root)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		fmt.Fprintf(e.Stdout, "no runs in %s\n", root)
		return nil
	}
	table := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "RUN\tSTATUS\tSHEET\tSTARTED\tDURATION")
	for i := len(ids) - 1; i >= 0; i-- {
		run, err := rundir.Open(root, deny, ids[i])
		if err != nil {
			return err
		}
		view, err := BuildStatus(run, time.Now())
		if err != nil {
			fmt.Fprintf(table, "%s\tunreadable\t%v\t\t\n", ids[i], err)
			continue
		}
		status, started, duration := view.Status, "", ""
		if awaitsDriver(status) && !view.Driven {
			status += " (no process)"
		}
		if view.Status != "starting" {
			started = view.StartedAt.Local().Format("2006-01-02 15:04:05")
			duration = roundSeconds(view.ElapsedSeconds)
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", view.RunID, status, filepath.Base(view.Sheet), started, duration)
	}
	return table.Flush()
}
