package cli

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// FormatEvent renders one events.jsonl entry as a line for people: time, the step in brackets
// and what happened. The time is shown in the local zone.
func FormatEvent(event map[string]any) string {
	var when string
	if stamp, err := time.Parse(time.RFC3339Nano, text(event, "time")); err == nil {
		when = stamp.Local().Format(time.TimeOnly)
	}
	line := when
	if step := text(event, "step"); step != "" {
		line += " [" + step + "]"
	}
	return line + " " + describeEvent(event)
}

// describeEvent is the part of the line after time and step.
func describeEvent(event map[string]any) string {
	switch kind := text(event, "type"); kind {
	case rundir.EventRunStart:
		return fmt.Sprintf("run started: %s (%d steps)", text(event, "sheet"), number(event, "steps"))
	case rundir.EventStepStart:
		line := fmt.Sprintf("attempt %d (%s)", number(event, "attempt"), text(event, "kind"))
		if fixOf := text(event, "fix_of"); fixOf != "" {
			line += ", fix for " + fixOf
		}
		return line
	case rundir.EventCommand:
		return "  $ " + text(event, "command")
	case rundir.EventCommandEnd:
		line := fmt.Sprintf("  exit %d", number(event, "exit"))
		if event["timed_out"] == true {
			line += ", timed out"
		}
		if last := rawText(event, "last_line"); last != "" {
			line += fmt.Sprintf(", last line %q", last)
		}
		return line
	case rundir.EventExpect:
		if event["passed"] == true {
			return "  expect ok"
		}
		return "  expect failed: " + strings.Join(texts(event, "failures"), "; ")
	case rundir.EventJobLaunch:
		return "  launching job: " + text(event, "command")
	case rundir.EventJobStart:
		return fmt.Sprintf("  job started, pid %d", number(event, "pid"))
	case rundir.EventJobStatus:
		if event["unreliable"] == true {
			return "  job status unreliable"
		}
		return fmt.Sprintf("  job status %s: %q", text(event, "verdict"), rawText(event, "last_line"))
	case rundir.EventJobEnd:
		if reason := text(event, "reason"); reason != "" {
			return "  job ended: " + reason
		}
		return fmt.Sprintf("  job ended with exit %d", number(event, "exit"))
	case rundir.EventStepEnd:
		if event["ok"] == true {
			return "ok"
		}
		return "failed: " + text(event, "reason")
	case rundir.EventRetry:
		return fmt.Sprintf("  retry %d of %d: %s", number(event, "retry"), number(event, "retries"), text(event, "why"))
	case rundir.EventTriage:
		line := "  triage: " + text(event, "decision")
		if fix := text(event, "fix_id"); fix != "" {
			line += " " + fix
		}
		if notes := rawText(event, "notes"); notes != "" {
			line += fmt.Sprintf(" (%s)", capout.Escape(strings.ReplaceAll(notes, "\n", "; "), ""))
		}
		return line
	case rundir.EventModelCall:
		return fmt.Sprintf("  model call %d (%s): %d tool calls, %d tokens in, %d out, %d ms", number(event, "n"), text(event, "role"),
			number(event, "tool_calls"), number(event, "tokens_in"), number(event, "tokens_out"), number(event, "model_ms"))
	case rundir.EventMCPCall:
		outcome := "failed"
		if event["ok"] == true {
			outcome = "ok"
		}
		return fmt.Sprintf("  MCP call %s: %s, %d ms, %d bytes", text(event, "tool"), outcome, number(event, "ms"), number(event, "bytes"))
	case rundir.EventNudge:
		return fmt.Sprintf("  nudge %d of %d: %s", number(event, "nudge"), number(event, "of"), text(event, "why"))
	case rundir.EventModelResult:
		line := fmt.Sprintf("  model result (%s): %s", text(event, "role"), text(event, "outcome"))
		if decision := text(event, "decision"); decision != "" {
			line += ", decision " + decision
		}
		return line + fmt.Sprintf(", %d nudges, %d tool rounds", number(event, "nudges"), number(event, "tool_rounds"))
	case rundir.EventEscalation:
		return fmt.Sprintf("escalated: %s, incident %s", text(event, "reason"), text(event, "incident"))
	case rundir.EventJudgeRound:
		return fmt.Sprintf("  judge round %d (mode %s): %s", number(event, "round"), text(event, "mode"), text(event, "dir"))
	case rundir.EventVerdict:
		return fmt.Sprintf("  verdict of round %d: %s", number(event, "round"), text(event, "verdict"))
	case rundir.EventFixesApplied:
		return fmt.Sprintf("  applied %d edits to %d files", number(event, "edits"), len(texts(event, "files")))
	case rundir.EventFollowup:
		return "  follow-up run " + text(event, "run") + ": " + text(event, "sheet")
	case rundir.EventWarning:
		return "  warning: " + text(event, "message")
	case rundir.EventResume:
		return "run resumed, it was " + text(event, "from_status")
	case rundir.EventRunEnd:
		line := "run ended: " + text(event, "status")
		if reason := text(event, "reason"); reason != "" {
			line += " (" + reason + ")"
		}
		return line
	default:
		return genericEvent(kind, event)
	}
}

// genericEvent shows an event this formatter has no wording for as its type and fields.
func genericEvent(kind string, event map[string]any) string {
	fields := maps.Clone(event)
	for _, common := range []string{"time", "type", "step", "attempt"} {
		delete(fields, common)
	}
	line := kind
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		line += fmt.Sprintf(" %s=%s", key, capout.Escape(fmt.Sprint(fields[key]), ""))
	}
	return line
}

// text returns a string field of an event. Events carry command output and model answers, so
// control characters are escaped: nothing in a run's events may act on the terminal.
func text(event map[string]any, key string) string {
	return capout.Escape(rawText(event, key), "")
}

// rawText is text without the escaping, for callers that quote or escape the value themselves.
func rawText(event map[string]any, key string) string {
	value, _ := event[key].(string)
	return value
}

func number(event map[string]any, key string) int {
	value, _ := event[key].(float64)
	return int(value)
}

func texts(event map[string]any, key string) []string {
	values, _ := event[key].([]any)
	var out []string
	for _, value := range values {
		out = append(out, capout.Escape(fmt.Sprint(value), ""))
	}
	return out
}

// eventPrinter prints the events of a run that were appended since it last looked, as lines
// FormatEvent makes. `run`, `resume` and `tail -f` all use it.
type eventPrinter struct {
	run    *rundir.Run
	out    io.Writer
	offset int64
	// ended is set once the run_end event was printed.
	ended bool
}

// newEventPrinter starts at the beginning of events.jsonl, or at its end when fromEnd is set
// (a resume only shows what the resumed engine does).
func newEventPrinter(run *rundir.Run, out io.Writer, fromEnd bool) *eventPrinter {
	printer := &eventPrinter{run: run, out: out}
	if info, err := os.Stat(run.Path("events.jsonl")); fromEnd && err == nil {
		printer.offset = info.Size()
	}
	return printer
}

// print writes the complete lines added to events.jsonl since the last call. A line the
// engine is still writing is left for the next call.
func (p *eventPrinter) print() error {
	content, err := os.ReadFile(p.run.Path("events.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if int64(len(content)) < p.offset { // a resume cut a torn line off
		p.offset = int64(len(content))
	}
	fresh := content[p.offset:]
	fresh = fresh[:bytes.LastIndexByte(fresh, '\n')+1]
	p.offset += int64(len(fresh))
	events, err := rundir.ParseEvents(fresh)
	if err != nil {
		return err
	}
	for _, event := range events {
		fmt.Fprintln(p.out, FormatEvent(event))
		if text(event, "type") == rundir.EventRunEnd {
			p.ended = true
		}
	}
	return nil
}
