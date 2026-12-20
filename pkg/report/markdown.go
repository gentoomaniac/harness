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
// through clean: report.md is read in terminals, pasted into notes and shown by MCP clients.
func (r *Report) Markdown() string {
	var out strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	count := r.count

	line("# Run report %s\n", clean(r.RunID))
	if r.Running {
		line("**This run has not ended** (status %s). The numbers are as of this report; build it again later with `harness report %s`.\n", clean(r.Status), safe(r.RunID))
	}
	if r.Incomplete != "" {
		line("**Incomplete evidence:** %s. Counts marked with ≥ are lower bounds.\n", safe(r.Incomplete))
	}
	line("- sheet: %s", clean(r.Sheet))
	if r.FailureNamesNote != "" {
		line("- note: %s", clean(r.FailureNamesNote))
	}
	line("- result: %s%s", clean(r.Status), reasonSuffix(r.Reason))
	line("- unattended: %s", r.Unattended)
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
		line("| %s | %s | %s | %s | %s | %s | %s | %s/%s | %s |", clean(step.ID), clean(kind), clean(outcome),
			count(step.Attempts), count(step.Retries), count(step.Triage), count(step.Nudges), count(step.TokensIn), count(step.TokensOut), duration(step.Seconds))
	}
	if r.Omitted.Steps > 0 {
		line("\n+%d more step starts of steps beyond the first %d are counted in the totals but not listed.", r.Omitted.Steps, maxSteps)
	}

	line("\n## Failures caught\n")
	if len(r.Failures) == 0 {
		line("none")
	} else {
		line("| failure type | name | failures | retries | triage calls | escalations | incidents |")
		line("|---|---|---|---|---|---|---|")
		for _, failure := range r.Failures {
			line("| %s | %s | %s | %s | %s | %s | %s |", clean(failure.Type), clean(failure.Name),
				count(failure.Failures), count(failure.Retries), count(failure.Triage), count(failure.Escalations), count(failure.Incidents))
		}
	}
	if r.Omitted.FailureEvents > 0 {
		line("\n+%d more failure counts of types beyond the first %d are not listed.", r.Omitted.FailureEvents, maxFailureTypes)
	}
	if r.Omitted.Incidents > 0 {
		line("\n+%d more incident files beyond the first %d are not counted above.", r.Omitted.Incidents, maxIncidents)
	}

	m, t := r.Model, r.Time
	line("\n## Model and time\n")
	line("- model calls: %s (%s requests, %s nudges, %s MCP tool calls)", count(m.Calls), count(m.Requests), count(m.Nudges), count(m.MCPCalls))
	line("- tokens: %s in, %s out", count(m.TokensIn), count(m.TokensOut))
	line("- model time %s (%s of wall time), job time %s (%s)", duration(t.ModelSeconds), percent(t.ModelSeconds, t.WallSeconds), duration(t.JobSeconds), percent(t.JobSeconds, t.WallSeconds))

	line("\n## Judge and fixes\n")
	line("- judge rounds: %s", count(r.Judge.Rounds))
	for _, verdict := range r.Judge.Verdicts {
		fixes := ""
		if verdict.Fixes != "" {
			fixes = ", fix list " + clean(verdict.Fixes)
		}
		line("  - round %d: %s%s", verdict.Round, clean(verdict.Verdict), fixes)
	}
	if r.Omitted.Verdicts > 0 {
		line("  - +%d more verdicts are not listed: the first %d and the latest are", r.Omitted.Verdicts, maxVerdicts-1)
	}
	line("- fix rounds applied: %s (%s edits)", count(r.Judge.FixRounds), count(r.Judge.FixEdits))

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
		caught = append(caught, fmt.Sprintf("%s x%s", clean(name), r.count(failure.Failures)))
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
	count := r.count
	if r.Incomplete != "" {
		line("- **incomplete evidence:** %s; counts marked ≥ are lower bounds", safe(r.Incomplete))
	}
	if omitted := r.omissions(); omitted != "" {
		line("- **not listed:** %s; the totals include them", omitted)
	}
	line("- run %s: %s%s, unattended: %s", clean(r.RunID), clean(r.Status), reasonSuffix(r.Reason), r.Unattended)
	line("- steps: %s of %s passed, %s attempts, %s retries", count(passed), stepTotal(r.StepsTotal, r.stepsReachedCount()), count(attempts), count(retries))
	line("- failures caught: %s", strings.Join(caught, ", "))
	line("- harness interventions: %s triage calls, %s nudges, %s escalations", count(triage), count(nudges), count(escalations))
	line("- judge: %d rounds (%s), %d fix rounds", r.Judge.Rounds, orNone(strings.Join(verdicts, ", ")), r.Judge.FixRounds)
	line("- model: %s calls, %s tokens in, %s out", count(r.Model.Calls), count(r.Model.TokensIn), count(r.Model.TokensOut))
	line("- time: wall %s, model %s (%s), jobs %s (%s)", duration(r.Time.WallSeconds), duration(r.Time.ModelSeconds), percent(r.Time.ModelSeconds, r.Time.WallSeconds), duration(r.Time.JobSeconds), percent(r.Time.JobSeconds, r.Time.WallSeconds))
	return out.String()
}

// omissions says what the caps left out of the lists, or is empty if they left out nothing.
func (r *Report) omissions() string {
	var parts []string
	for _, omitted := range []struct {
		count int
		what  string
	}{{r.Omitted.Steps, "step starts"}, {r.Omitted.Incidents, "incident files"}, {r.Omitted.FailureEvents, "failure counts"}, {r.Omitted.Verdicts, "verdicts"}} {
		if omitted.count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", omitted.count, omitted.what))
		}
	}
	return strings.Join(parts, ", ")
}

// count prints a number, as a lower bound ("≥ 3") when the report is partial.
func (r *Report) count(n int) string {
	if r.partial() {
		return fmt.Sprintf("≥ %d", n)
	}
	return fmt.Sprint(n)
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

// lookalikes replace the three characters that could end a code span or a table cell or escape
// the end of a span; a code span cannot hold a backtick, and a trailing backslash is
// unpredictable in tables. They run before OneLine, which writes control characters as \uXXXX.
var lookalikes = strings.NewReplacer("`", "'", "|", "¦", `\`, "＼")

// safe makes an untrusted text (command output, model text, a verdict, the sheet) one short
// line without a character that could end a code span or a table cell.
func safe(text string) string {
	return capout.OneLine(lookalikes.Replace(text), maxCellRunes)
}

// clean is safe as a Markdown code span, which is how report.md shows every untrusted value:
// inside a span a heading marker, a link, HTML or emphasis is plain text, so no value can
// change the structure of the report or of the page that shows it. Empty text stays empty.
func clean(text string) string {
	if text = safe(text); text != "" {
		return "`" + text + "`"
	}
	return ""
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return " (" + clean(reason) + ")"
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
