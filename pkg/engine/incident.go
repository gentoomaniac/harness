package engine

import (
	"fmt"
	"strings"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// writeIncident writes incidents/<n>-<step>.md and returns its path. The file is what a person
// (or the judge) reads to see why the run did not go on, so it holds the capped output and
// points to the full log.
func (e *Engine) writeIncident(step runsheet.Step, attempt int, result stepResult, notes string) (string, error) {
	path, err := e.run.NewIncidentPath(step.ID)
	if err == nil {
		err = e.run.CheckIn("incidents", path)
	}
	if err != nil {
		return "", err
	}
	limits := e.opts.Config.Limits
	output, _ := capout.Cap(result.Output, limits.OutputLines, limits.OutputBytes)
	// Output, failures and notes come from commands and from a model; whoever reads the file
	// in a terminal must not get their escape sequences.
	output = capout.Escape(output, "\n\t")

	var b strings.Builder
	title := step.ID
	if step.Title != "" {
		title += ": " + step.Title
	}
	fmt.Fprintf(&b, "# Incident: %s\n\n", title)
	fmt.Fprintf(&b, "- run: %s\n- step: %s (kind %s)\n- attempt: %d\n- reason: %s\n- on_fail: %s\n",
		e.run.ID, step.ID, step.Kind, attempt, result.Reason, step.OnFail)
	if result.Command != "" {
		fmt.Fprintf(&b, "- command: `%s`\n", capout.Escape(result.Command, ""))
	}
	if result.LogPath != "" {
		fmt.Fprintf(&b, "- full log: %s\n", result.LogPath)
	}
	b.WriteString("\n## Failures\n\n")
	for _, failure := range result.Failures {
		fmt.Fprintf(&b, "- %s\n", capout.Escape(failure, ""))
	}
	fmt.Fprintf(&b, "\n## Output\n\n~~~~\n%s~~~~\n", withFinalNewline(output))
	if notes != "" {
		fmt.Fprintf(&b, "\n## Triage notes\n\n%s\n", capout.Escape(notes, "\n"))
	}
	return path, rundir.WriteFileAtomically(path, []byte(b.String()), 0o600)
}

func withFinalNewline(text string) string {
	if text == "" || strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}
