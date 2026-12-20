package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/gentoomaniac/harness/pkg/report"
)

// Report is `harness report`: it builds the report of a run (the latest when id is empty) from
// its state and journal, stores it as report.md and prints it, or prints it as JSON.
func (e Env) Report(id string, asJSON bool) error {
	run, err := e.openRun(id)
	if err != nil {
		return err
	}
	rep, err := report.BuildForRun(context.Background(), run, time.Now())
	if err != nil {
		return err
	}
	if err := report.Write(run, rep); err != nil {
		return err
	}
	if asJSON {
		encoder := json.NewEncoder(e.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(rep)
	}
	_, err = fmt.Fprint(e.Stdout, rep.Markdown())
	return err
}
