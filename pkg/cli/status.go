package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// StatusView is what `harness status` shows and, as JSON, what `harness status --json`
// prints. The JSON names are part of the interface for scripts and coordinating agents
// (docs/usage.md lists them); add fields, do not rename them.
type StatusView struct {
	RunID  string `json:"run_id"`
	Folder string `json:"folder"`
	// Sheet is the path of the run sheet.
	Sheet string `json:"sheet"`
	// Status is the state.json status, or "starting" before the run has written one.
	Status string `json:"status"`
	// Driven is whether a harness process holds the run's lock; false for a run that was
	// interrupted or killed (resume it). Only meaningful while the run is not finished.
	Driven    bool       `json:"driven"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	// ElapsedSeconds is the run's age, or its duration once it ended.
	ElapsedSeconds float64   `json:"elapsed_seconds"`
	Step           *StepView `json:"step,omitempty"`
	Job            *JobView  `json:"job,omitempty"`
	// Parent and Followup are the runs this one follows up and the run it started (apply_fixes then).
	Parent   string `json:"parent,omitempty"`
	Followup string `json:"followup,omitempty"`
	// JudgeWait is the judge round the run waits for a verdict of.
	JudgeWait *JudgeWaitView `json:"judge_wait,omitempty"`
	Counters  CounterView    `json:"counters"`
	// LastIncident is the newest incident file, if the run has one.
	LastIncident *IncidentView `json:"last_incident,omitempty"`
}

// StepView is the current step; absent once all steps have passed.
type StepView struct {
	// Index counts from 1; Total is the number of steps in the sheet (0 if unknown).
	Index   int    `json:"index"`
	Total   int    `json:"total"`
	ID      string `json:"id"`
	Kind    string `json:"kind,omitempty"`
	Attempt int    `json:"attempt"`
}

// JobView is the long job a run waits for.
type JobView struct {
	PID            int     `json:"pid"`
	Alive          bool    `json:"alive"`
	Phase          string  `json:"phase"`
	ElapsedSeconds float64 `json:"elapsed_seconds"`
	// LastStatus is the last line of the newest status reading of the job's step.
	LastStatus string `json:"last_status,omitempty"`
}

// JudgeWaitView is a judge round that waits for its verdict: put verdict.md (and fixes.json)
// into Folder or run `harness verdict`, then `harness resume`.
type JudgeWaitView struct {
	Round  int    `json:"round"`
	Folder string `json:"folder"`
}

// CounterView sums the counters of all steps.
type CounterView struct {
	Attempts    int `json:"attempts"`
	Retries     int `json:"retries"`
	TriageCalls int `json:"triage_calls"`
	JudgeRound  int `json:"judge_round"`
}

// IncidentView names an incident file and why the run did not go on.
type IncidentView struct {
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
}

// BuildStatus reads the run's state and events. A run that has no state.json yet (a detached
// run that is still starting) has status "starting".
func BuildStatus(run *rundir.Run, now time.Time) (StatusView, error) {
	events, err := run.ReadEvents()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return StatusView{RunID: run.ID, Folder: run.Dir}, err
	}
	return BuildStatusFrom(run, now, events)
}

// BuildStatusFrom is BuildStatus for a caller that has read the events itself, or only some of
// them, or none: what comes from the events (the number of steps, the kind of the step, the last
// job line, the reason of the last incident) is then left empty when they do not show it.
func BuildStatusFrom(run *rundir.Run, now time.Time, events []map[string]any) (StatusView, error) {
	view := StatusView{RunID: run.ID, Folder: run.Dir, Status: "starting", Driven: run.Locked()}
	state, err := run.LoadState()
	if errors.Is(err, os.ErrNotExist) {
		return view, nil
	}
	if err != nil {
		return view, err
	}

	view.Sheet = state.SheetPath
	view.Status = string(state.Status)
	view.StartedAt = state.StartedAt
	view.EndedAt = state.EndedAt
	end := now
	if state.EndedAt != nil {
		end = *state.EndedAt
	}
	view.ElapsedSeconds = end.Sub(state.StartedAt).Seconds()
	view.Parent, view.Followup = state.Parent, state.Followup
	view.Counters.JudgeRound = state.JudgeRound
	for _, counters := range state.Counters {
		view.Counters.Attempts += counters.Attempts
		view.Counters.Retries += counters.Retries
		view.Counters.TriageCalls += counters.TriageCalls
	}

	if state.StepID != "" {
		view.Step = &StepView{
			Index: state.Step + 1, Total: stepTotal(state, events), ID: state.StepID,
			Kind: stepKind(events, state.StepID), Attempt: state.Counters[state.StepID].Attempts,
		}
	}
	if job := state.Job; job != nil {
		view.Job = &JobView{
			PID: job.PID, Alive: execx.Alive(job.Job), Phase: string(job.Phase),
			ElapsedSeconds: now.Sub(job.StartedAt).Seconds(), LastStatus: lastJobStatus(events, job.StepID),
		}
	}
	if wait := state.JudgeWait; wait != nil {
		view.JudgeWait = &JudgeWaitView{Round: wait.Round, Folder: wait.VerdictDir}
	}
	view.LastIncident = lastIncident(run, events)
	return view, nil
}

// stepTotal is the number of steps the sheet had when the run started (0 if unknown). The
// state has it; a run from before that falls back on its first event, which a journal read
// from its tail no longer holds.
func stepTotal(state *rundir.State, events []map[string]any) int {
	if state.Steps > 0 {
		return state.Steps
	}
	for _, event := range events {
		if text(event, "type") == rundir.EventRunStart {
			return number(event, "steps")
		}
	}
	return 0
}

// stepKind is the kind named by the newest step_start of the step.
func stepKind(events []map[string]any, stepID string) string {
	for i := len(events) - 1; i >= 0; i-- {
		if text(events[i], "type") == rundir.EventStepStart && text(events[i], "step") == stepID {
			return text(events[i], "kind")
		}
	}
	return ""
}

// lastJobStatus is the last line of the newest job_status event of the step.
func lastJobStatus(events []map[string]any, stepID string) string {
	for i := len(events) - 1; i >= 0; i-- {
		if text(events[i], "type") == rundir.EventJobStatus && text(events[i], "step") == stepID {
			if line := text(events[i], "last_line"); line != "" {
				return line
			}
		}
	}
	return ""
}

// lastIncident is the newest incident file of the run (they are numbered), with the reason
// from the newest event that names an incident.
func lastIncident(run *rundir.Run, events []map[string]any) *IncidentView {
	files, err := filepath.Glob(run.Path("incidents", "*.md"))
	if err != nil || len(files) == 0 {
		return nil
	}
	incident := &IncidentView{Path: files[len(files)-1]}
	for i := len(events) - 1; i >= 0; i-- {
		if text(events[i], "incident") == incident.Path {
			incident.Reason = text(events[i], "reason")
			break
		}
	}
	return incident
}

// Status is `harness status`: one screen about a run, or JSON for machines. An empty id means
// the latest run.
func (e Env) Status(id string, asJSON bool) error {
	run, err := e.openRun(id)
	if err != nil {
		return err
	}
	view, err := BuildStatus(run, time.Now())
	if err != nil {
		return err
	}
	if asJSON {
		encoder := json.NewEncoder(e.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(view)
	}
	RenderStatus(e.Stdout, view)
	return nil
}

// RenderStatus writes the one-screen form of a status.
func RenderStatus(w io.Writer, view StatusView) {
	row := func(name, format string, args ...any) {
		fmt.Fprintf(w, "%-9s %s\n", name, fmt.Sprintf(format, args...))
	}
	row("run", "%s  (%s)", view.RunID, view.Folder)
	if view.Sheet != "" {
		row("sheet", "%s", view.Sheet)
	}
	status := view.Status
	switch {
	case !awaitsDriver(view.Status), view.Driven:
	default:
		status += fmt.Sprintf(" (no harness process drives it; continue with: harness resume %s)", view.RunID)
	}
	row("status", "%s", status)
	if view.Step != nil {
		step := fmt.Sprintf("%d/%d  %s", view.Step.Index, view.Step.Total, view.Step.ID)
		if view.Step.Total == 0 {
			step = fmt.Sprintf("%d  %s", view.Step.Index, view.Step.ID)
		}
		if view.Step.Kind != "" {
			step += "  " + view.Step.Kind
		}
		row("step", "%s  attempt %d", step, view.Step.Attempt)
	}
	if job := view.Job; job != nil {
		alive := "alive"
		if !job.Alive {
			alive = "not running"
		}
		row("job", "pid %d %s, started %s ago, phase %s", job.PID, alive, roundSeconds(job.ElapsedSeconds), job.Phase)
		if job.LastStatus != "" {
			row("status:", "%s", job.LastStatus)
		}
	}
	if view.Parent != "" {
		row("parent", "%s", view.Parent)
	}
	if view.Followup != "" {
		row("followup", "%s", view.Followup)
	}
	if wait := view.JudgeWait; wait != nil {
		row("judge", "round %d: waiting for a verdict in %s; then harness resume %s", wait.Round, wait.Folder, view.RunID)
	}
	c := view.Counters
	row("counters", "attempts %d, retries %d, triage calls %d, judge round %d", c.Attempts, c.Retries, c.TriageCalls, c.JudgeRound)
	if view.Status != "starting" {
		row("time", "started %s, %s %s", view.StartedAt.Local().Format("2006-01-02 15:04:05"), elapsedWord(view), roundSeconds(view.ElapsedSeconds))
	}
	if incident := view.LastIncident; incident != nil {
		row("incident", "%s  %s", incident.Path, incident.Reason)
	}
}

// awaitsDriver is true for the statuses that need a harness process to make progress.
func awaitsDriver(status string) bool {
	return status == string(rundir.StatusRunning) || status == string(rundir.StatusWaitingJob)
}

func elapsedWord(view StatusView) string {
	if view.EndedAt != nil {
		return "took"
	}
	return "running for"
}

// roundSeconds formats a number of seconds as a duration rounded to whole seconds.
func roundSeconds(seconds float64) string {
	return time.Duration(seconds * float64(time.Second)).Round(time.Second).String()
}
