package report

import (
	"fmt"
	"strings"
	"time"

	"github.com/gentoomaniac/harness/pkg/capout"
)

// maxCellRunes caps every text of the journal or the sheet that reaches report.md.
const maxCellRunes = 80

// Markdown renders the report. Every text that came from a command, a model or a sheet goes
// through clean: report.md is read in terminals and pasted into notes.
func (r *Report) Markdown() string {
	var out strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }

	line("# Run report %s\n", clean(r.RunID))
	if r.Running {
		line("**This run has not ended** (status %s). The numbers are as of this report; build it again later with `harness report %s`.\n", clean(r.Status), clean(r.RunID))
	}
	line("- sheet: %s", clean(r.Sheet))
	line("- result: %s%s", clean(r.Status), reasonSuffix(r.Reason))
	line("- unattended: %s", yesNo(r.Unattended))
	line("- started: %s, wall time %s", r.StartedAt.UTC().Format(time.RFC3339), duration(r.Time.WallSeconds))
	if r.Parent != "" {
		line("- follows up run: %s", clean(r.Parent))
	}
	if r.Followup != "" {
		line("- follow-up run: %s", clean(r.Followup))
	}
	if r.Warnings > 0 || r.SkippedLines > 0 {
		line("- warnings: %d, unreadable journal lines: %d", r.Warnings, r.SkippedLines)
	}

	line("\n## Steps (%s)\n", r.stepsReached())
	line("| step | kind | outcome | attempts | retries | triage | nudges | tokens in/out | time |")
	line("|---|---|---|---|---|---|---|---|---|")
	for _, step := range r.Steps {
		outcome := step.Outcome
		if step.Reason != "" {
			outcome += " (" + step.Reason + ")"
		}
		kind := step.Kind
		if step.FixOf != "" {
			kind += ", fix of " + step.FixOf
		}
		line("| %s | %s | %s | %d | %d | %d | %d | %d/%d | %s |", clean(step.ID), clean(kind), clean(outcome),
			step.Attempts, step.Retries, step.Triage, step.Nudges, step.TokensIn, step.TokensOut, duration(step.Seconds))
	}

	line("\n## Failures caught\n")
	if len(r.Failures) == 0 {
		line("none")
	} else {
		line("| failure type | name | failures | retries | triage calls | escalations | incidents |")
		line("|---|---|---|---|---|---|---|")
		for _, failure := range r.Failures {
			line("| %s | %s | %d | %d | %d | %d | %d |", clean(failure.Type), clean(failure.Name),
				failure.Failures, failure.Retries, failure.Triage, failure.Escalations, failure.Incidents)
		}
	}

	m, t := r.Model, r.Time
	line("\n## Model and time\n")
	line("- model calls: %d (%d requests, %d nudges, %d MCP tool calls)", m.Calls, m.Requests, m.Nudges, m.MCPCalls)
	line("- tokens: %d in, %d out", m.TokensIn, m.TokensOut)
	line("- model time %s (%s of wall time), job time %s (%s)", duration(t.ModelSeconds), percent(t.ModelSeconds, t.WallSeconds), duration(t.JobSeconds), percent(t.JobSeconds, t.WallSeconds))

	line("\n## Judge and fixes\n")
	line("- judge rounds: %d", r.Judge.Rounds)
	for _, verdict := range r.Judge.Verdicts {
		fixes := ""
		if verdict.Fixes != "" {
			fixes = ", fix list " + clean(verdict.Fixes)
		}
		line("  - round %d: %s%s", verdict.Round, clean(verdict.Verdict), fixes)
	}
	line("- fix rounds applied: %d (%d edits)", r.Judge.FixRounds, r.Judge.FixEdits)

	line("\n## Summary block\n")
	line("Paste this into research notes.\n")
	out.WriteString(r.SummaryBlock())
	return out.String()
}

// SummaryBlock is the compact Markdown block that ends the report, the same shape for every run
// so that runs and models can be compared line by line.
func (r *Report) SummaryBlock() string {
	var attempts, retries, triage, nudges, passed int
	for _, step := range r.Steps {
		attempts += step.Attempts
		retries += step.Retries
		triage += step.Triage
		nudges += step.Nudges
		if step.Outcome == "ok" && step.FixOf == "" {
			passed++
		}
	}
	var caught []string
	escalations := 0
	for _, failure := range r.Failures {
		escalations += failure.Escalations
		name := failure.Type
		if failure.Name != "" {
			name = failure.Name + " " + failure.Type
		}
		caught = append(caught, fmt.Sprintf("%s x%d", clean(name), failure.Failures))
	}
	if len(caught) == 0 {
		caught = []string{"none"}
	}
	verdicts := make([]string, 0, len(r.Judge.Verdicts))
	for _, verdict := range r.Judge.Verdicts {
		verdicts = append(verdicts, clean(verdict.Verdict))
	}

	var out strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	line("- run %s: **%s**%s, unattended: %s", clean(r.RunID), clean(r.Status), reasonSuffix(r.Reason), yesNo(r.Unattended))
	line("- steps: %d of %s passed, %d attempts, %d retries", passed, stepTotal(r.StepsTotal, r.stepsReachedCount()), attempts, retries)
	line("- failures caught: %s", strings.Join(caught, ", "))
	line("- harness interventions: %d triage calls, %d nudges, %d escalations", triage, nudges, escalations)
	line("- judge: %d rounds (%s), %d fix rounds", r.Judge.Rounds, orNone(strings.Join(verdicts, ", ")), r.Judge.FixRounds)
	line("- model: %d calls, %d tokens in, %d out", r.Model.Calls, r.Model.TokensIn, r.Model.TokensOut)
	line("- time: wall %s, model %s (%s), jobs %s (%s)", duration(r.Time.WallSeconds), duration(r.Time.ModelSeconds), percent(r.Time.ModelSeconds, r.Time.WallSeconds), duration(r.Time.JobSeconds), percent(r.Time.JobSeconds, r.Time.WallSeconds))
	return out.String()
}

func (r *Report) stepsReached() string {
	return fmt.Sprintf("%d of %s reached", r.stepsReachedCount(), stepTotal(r.StepsTotal, r.stepsReachedCount()))
}

// stepsReachedCount counts the steps of the sheet that started, not the steps of known fixes.
func (r *Report) stepsReachedCount() int {
	reached := 0
	for _, step := range r.Steps {
		if step.FixOf == "" {
			reached++
		}
	}
	return reached
}

func stepTotal(total, reached int) string {
	if total == 0 {
		return fmt.Sprintf("%d+", reached)
	}
	return fmt.Sprint(total)
}

// clean makes a text of the journal or the sheet safe for one cell: escaped, on one line, cut,
// and without the character that ends a table cell.
func clean(text string) string {
	return strings.ReplaceAll(capout.OneLine(text, maxCellRunes), "|", `\|`)
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return " (" + clean(reason) + ")"
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

func orNone(text string) string {
	if text == "" {
		return "none"
	}
	return text
}

func percent(part, whole float64) string {
	if whole <= 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", 100*part/whole)
}

// duration prints seconds with the precision that matters: tenths below a minute, whole seconds above.
func duration(seconds float64) string {
	d := time.Duration(seconds * float64(time.Second))
	if d < time.Minute {
		return d.Round(100 * time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

// The journal is generic JSON; these read a field without assuming it is there or has its type.

func text(event map[string]any, key string) string {
	value, _ := event[key].(string)
	return value
}

func number(event map[string]any, key string) int {
	value, _ := event[key].(float64)
	return int(value)
}

func flag(event map[string]any, key string) bool {
	value, _ := event[key].(bool)
	return value
}

// eventTime is the event's time, or the zero time if it has none.
func eventTime(event map[string]any) time.Time {
	parsed, _ := time.Parse(time.RFC3339Nano, text(event, "time"))
	return parsed
}
