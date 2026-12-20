package rundir

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
)

// Event types written to events.jsonl; design.md §9 says what each carries.
const (
	EventRunStart   = "run_start"
	EventStepStart  = "step_start"
	EventCommand    = "command"
	EventCommandEnd = "command_end"
	EventJobStart   = "job_start"
	EventJobStatus  = "job_status"
	EventJobEnd     = "job_end"
	EventExpect     = "expect"
	EventStepEnd    = "step_end"
	EventRetry      = "retry"
	EventTriage     = "triage"
	// EventModelCall is one request to the model and its answer (tokens, time); EventNudge a
	// reminder to call finish_step; EventModelResult the end of a model call (design.md §6).
	EventModelCall   = "model_call"
	EventNudge       = "nudge"
	EventModelResult = "model_result"
	EventEscalation  = "escalation"
	// EventMCPCall is one call of an MCP tool by a model (design.md §8).
	EventMCPCall = "mcp_call"
	EventResume  = "resume"
	EventRunEnd  = "run_end"
	// EventJudgeRound starts a judge round; EventVerdict records the verdict that ended it
	// (design.md §5).
	EventJudgeRound = "judge_round"
	EventVerdict    = "verdict"
	// EventFixesApplied records the edits of a fix list that were applied (design.md §5).
	EventFixesApplied = "fixes_applied"
	// EventWarning records something legal that is probably not what was meant, for example the
	// fix list that came with an approval, which is ignored.
	EventWarning = "warning"
	// EventFollowup records that an apply_fixes step started a follow-up run (design.md §5).
	EventFollowup = "followup"
	// EventJournalRepaired records that a torn last line of events.jsonl was cut off.
	EventJournalRepaired = "journal_repaired"
	// EventJobLaunch is written before a long job is started (design.md §5, launch handshake).
	EventJobLaunch = "job_launch"
	// EventJobAbandoned records that a resume dropped a job whose launch was not finished.
	EventJobAbandoned = "job_abandoned"
	// EventSandbox records the images (by id) a run's containers use, at its start;
	// EventSandboxWaiver a boundary the config or a step lifts (design.md §14); EventContainer
	// the end of one attempt's container; EventContainerAbandoned the removal of what a crashed
	// attempt left.
	EventSandbox            = "sandbox"
	EventSandboxWaiver      = "sandbox_waiver"
	EventContainer          = "container"
	EventContainerAbandoned = "container_abandoned"
	// EventTimeoutOverruled records that a recorded timeout was dropped: the job's exit file
	// says it ended before the deadline (design.md §5).
	EventTimeoutOverruled = "timeout_overruled"
)

// Event is one line of events.jsonl: a flat JSON object with the common keys time, type, step
// and attempt, and the event's own Fields next to them.
type Event struct {
	Time    time.Time
	Type    string
	Step    string
	Attempt int
	Fields  map[string]any
}

// MarshalJSON flattens Fields into the object. The common keys win over a field of the same name.
func (e Event) MarshalJSON() ([]byte, error) {
	flat := make(map[string]any, len(e.Fields)+4)
	for key, value := range e.Fields {
		flat[key] = value
	}
	flat["time"] = e.Time.UTC().Format(time.RFC3339Nano)
	flat["type"] = e.Type
	if e.Step != "" {
		flat["step"] = e.Step
	}
	if e.Attempt != 0 {
		flat["attempt"] = e.Attempt
	}
	return json.Marshal(flat)
}

// AppendEvent appends the event as one line and fsyncs, so the log survives a crash up to the
// last event.
func (r *Run) AppendEvent(event Event) error {
	line, err := json.Marshal(event)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(r.Path(eventsFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open events: %w", err)
	}
	defer file.Close()
	if _, err := file.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write event: %w", err)
	}
	return file.Sync()
}

// RepairEvents cuts a torn last line off events.jsonl: a crash in the middle of an append
// leaves a line without its newline, and the next append would glue its event to it. It returns
// the number of bytes dropped. Call it under the run lock before the first append.
func (r *Run) RepairEvents() (dropped int, err error) {
	file, err := os.OpenFile(r.Path(eventsFile), os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer file.Close()
	content, err := io.ReadAll(file)
	if err != nil {
		return 0, err
	}
	keep := bytes.LastIndexByte(content, '\n') + 1
	if keep == len(content) {
		return 0, nil
	}
	if err := file.Truncate(int64(keep)); err != nil {
		return 0, err
	}
	return len(content) - keep, nil
}

// ReadEvents returns the events of the run as generic objects, oldest first; tests and
// `harness report` use it. A last line without its newline is a torn write and is skipped.
func (r *Run) ReadEvents() ([]map[string]any, error) {
	content, err := os.ReadFile(r.Path(eventsFile))
	if err != nil {
		return nil, err
	}
	events, err := ParseEvents(content)
	if err != nil {
		return nil, fmt.Errorf("events of run %s: %w", r.ID, err)
	}
	return events, nil
}

// ReadEventsTail is ReadEvents for the last maxBytes of the journal only, which is all a caller
// that asks for "the last events" needs from a journal of any size. The line the cut falls in
// is dropped, since it is not whole.
func (r *Run) ReadEventsTail(maxBytes int64) ([]map[string]any, error) {
	file, err := os.Open(r.Path(eventsFile))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	start := max(info.Size()-maxBytes, 0)
	content := make([]byte, info.Size()-start)
	if _, err := file.ReadAt(content, start); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if start > 0 {
		content = content[bytes.IndexByte(content, '\n')+1:]
	}
	events, err := ParseEvents(content)
	if err != nil {
		return nil, fmt.Errorf("events of run %s: %w", r.ID, err)
	}
	return events, nil
}

// maxEventLineBytes is the longest journal line EachEvent reads; the engine writes lines far
// shorter, so a longer one is damage or tampering and is skipped.
const maxEventLineBytes = 64 << 10

// eventsCancelCheck is how many lines EachEvent reads between looks at its context.
const eventsCancelCheck = 256

// EachEvent streams the journal to fn, oldest first, holding one line at a time. Lines that are
// longer than maxEventLineBytes or not JSON are skipped and counted; a last line without its
// newline is a torn write and is not read, and is counted as skipped too. A run without a
// journal has no events. The journal must be a regular file that is not a symlink. It stops
// with the context's error when ctx ends, and after maxBytes of journal: truncated says that
// more of it was left unread.
func (r *Run) EachEvent(ctx context.Context, maxBytes int64, fn func(event map[string]any)) (skipped int, truncated bool, err error) {
	file, err := openRegular(r.Path(eventsFile))
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, maxEventLineBytes)
	tooLong := false
	var consumed int64
	for lines := 0; ; lines++ {
		if lines%eventsCancelCheck == 0 && ctx.Err() != nil {
			return skipped, false, ctx.Err()
		}
		if consumed >= maxBytes {
			_, peekErr := reader.Peek(1)
			return skipped, peekErr == nil, nil
		}
		line, err := reader.ReadSlice('\n')
		consumed += int64(len(line))
		if errors.Is(err, bufio.ErrBufferFull) {
			tooLong = true
			continue
		}
		if err != nil {
			if len(line) > 0 && errors.Is(err, io.EOF) {
				skipped++ // the torn last line
			}
			return skipped, false, ignoreEOF(err)
		}
		var event map[string]any
		if tooLong || json.Unmarshal(line, &event) != nil {
			skipped++
		} else {
			fn(event)
		}
		tooLong = false
	}
}

func ignoreEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// ParseEvents parses lines of events.jsonl; text after the last newline is a torn write and is
// skipped.
func ParseEvents(content []byte) ([]map[string]any, error) {
	content = content[:bytes.LastIndexByte(content, '\n')+1]
	var events []map[string]any
	for line := range bytes.SplitSeq(content, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, nil
}
