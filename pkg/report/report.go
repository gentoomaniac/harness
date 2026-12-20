// Package report builds report.md of a run (R11, design.md §9): what happened, what the harness
// had to catch, what the model cost, in one format for every sheet and model, so runs can be
// compared. It reads state.json and streams events.jsonl; it changes nothing but report.md.
package report

import (
	"cmp"
	"slices"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// Summarizer is the seam for the optional model-written summary (R2): it gets the finished
// Markdown report and returns a short prose summary to put above it. Nothing implements it yet
// and the harness never calls it by default.
type Summarizer interface {
	Summarize(markdown string) (string, error)
}

// Report is everything report.md shows; `harness report --json` prints it as it is.
type Report struct {
	RunID string `json:"run_id"`
	Sheet string `json:"sheet"`
	// Status is the run's state.json status; Running is true while the run has not ended (it may
	// be driven, waiting for a job or a verdict, or have died: `harness status` tells which).
	Status  string `json:"status"`
	Running bool   `json:"running"`
	// Reason is why the run ended other than done (run_end).
	Reason    string     `json:"reason,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	// Parent and Followup are the runs this one follows up and the run it started.
	Parent   string `json:"parent,omitempty"`
	Followup string `json:"followup,omitempty"`
	// Unattended is true when nobody had to resume the run or hand in a verdict: no resume event.
	Unattended bool `json:"unattended"`
	// StepsTotal is the number of steps of the sheet (0 if unknown).
	StepsTotal int         `json:"steps_total"`
	Steps      []StepRow   `json:"steps"`
	Failures   []FailedRow `json:"failures"`
	Model      ModelTotals `json:"model"`
	Time       TimeTotals  `json:"time"`
	Judge      JudgeTotals `json:"judge"`
	// Warnings is the number of warning events; SkippedLines the journal lines that could not be
	// read (too long or damaged).
	Warnings     int `json:"warnings"`
	SkippedLines int `json:"skipped_lines"`
}

// StepRow is one step, or one step of a known fix, in the order it first started.
type StepRow struct {
	ID   string `json:"id"`
	Kind string `json:"kind,omitempty"`
	// FixOf is the step a known fix belongs to; such a row is not a step of the sheet.
	FixOf string `json:"fix_of,omitempty"`
	// Outcome is ok or failed after the last attempt, or running if it has not ended.
	Outcome string `json:"outcome"`
	// Reason is the failure type of the last failed attempt.
	Reason     string  `json:"reason,omitempty"`
	Attempts   int     `json:"attempts"`
	Retries    int     `json:"retries"`
	Triage     int     `json:"triage_calls"`
	Nudges     int     `json:"nudges"`
	ModelCalls int     `json:"model_calls"`
	TokensIn   int     `json:"tokens_in"`
	TokensOut  int     `json:"tokens_out"`
	Seconds    float64 `json:"seconds"`
}

// FailedRow counts what happened for one failure type. Name is the sheet's own name for it
// (report.failure_names), if it has one.
type FailedRow struct {
	Type        string `json:"type"`
	Name        string `json:"name,omitempty"`
	Failures    int    `json:"failures"`
	Retries     int    `json:"retries"`
	Triage      int    `json:"triage_calls"`
	Escalations int    `json:"escalations"`
	Incidents   int    `json:"incidents"`
}

// ModelTotals are the model calls of the run: a call is one conversation (a triage or an
// edit_from_words step), a request is one answer inside it.
type ModelTotals struct {
	Calls     int `json:"calls"`
	Requests  int `json:"requests"`
	Nudges    int `json:"nudges"`
	TokensIn  int `json:"tokens_in"`
	TokensOut int `json:"tokens_out"`
	MCPCalls  int `json:"mcp_calls"`
}

// TimeTotals split the run's wall time. Model is the time the model took to answer; Jobs the
// time of commands and long jobs. Both can be a little off the wall time: the harness's own
// work and waiting are in neither.
type TimeTotals struct {
	WallSeconds  float64 `json:"wall_seconds"`
	ModelSeconds float64 `json:"model_seconds"`
	JobSeconds   float64 `json:"job_seconds"`
}

// JudgeTotals are the judge rounds and the fix lists applied after them.
type JudgeTotals struct {
	Rounds   int          `json:"rounds"`
	Verdicts []VerdictRow `json:"verdicts"`
	// FixRounds is how many fix lists were applied; FixEdits their edits.
	FixRounds int `json:"fix_rounds"`
	FixEdits  int `json:"fix_edits"`
}

// VerdictRow is the verdict of a judge round; Fixes names the fix list that came with it.
type VerdictRow struct {
	Round   int    `json:"round"`
	Verdict string `json:"verdict"`
	Fixes   string `json:"fixes,omitempty"`
}

// Build reads the run and counts. failureNames is the sheet's report.failure_names; now ends the
// wall time of a run that has not ended.
func Build(run *rundir.Run, failureNames map[string]string, now time.Time) (*Report, error) {
	state, err := run.LoadState()
	if err != nil {
		return nil, err
	}
	rep := &Report{
		RunID: run.ID, Sheet: state.SheetPath, Status: string(state.Status), Running: state.EndedAt == nil,
		StartedAt: state.StartedAt, EndedAt: state.EndedAt, Parent: state.Parent, Followup: state.Followup,
		Unattended: true, StepsTotal: state.Steps,
	}
	counting := newCounting(rep, failureNames)
	rep.SkippedLines, err = run.EachEvent(counting.add)
	if err != nil {
		return nil, err
	}
	counting.finish(now)
	return rep, nil
}

// BuildForRun is Build for a caller that has only the run: the sheet it started from supplies
// the failure names. A sheet that is gone or no longer loads leaves the names out.
func BuildForRun(run *rundir.Run, now time.Time) (*Report, error) {
	var names map[string]string
	if state, err := run.LoadState(); err == nil {
		if sheet, err := runsheet.Load(state.SheetPath, state.Vars); err == nil {
			names = sheet.Report.FailureNames
		}
	}
	return Build(run, names, now)
}

// Write stores the Markdown of the report as report.md of the run.
func Write(run *rundir.Run, rep *Report) error {
	return rundir.WriteFileAtomically(run.Path("report.md"), []byte(rep.Markdown()), 0o600)
}

// counting folds the events of one run into a Report.
type counting struct {
	rep          *Report
	failureNames map[string]string
	steps        map[string]*StepRow
	stepOrder    []string // step ids in the order they first showed up
	failures     map[string]*FailedRow
	incidents    map[string]map[string]bool // failure type -> incident paths
	startedAt    map[string]time.Time       // step id -> start of its running attempt
	jobStartedAt map[string]time.Time       // step id -> start of its running job
	lastReason   map[string]string          // step id -> failure type of its last failed attempt
}

func newCounting(rep *Report, failureNames map[string]string) *counting {
	return &counting{
		rep: rep, failureNames: failureNames, steps: map[string]*StepRow{}, failures: map[string]*FailedRow{},
		incidents: map[string]map[string]bool{}, startedAt: map[string]time.Time{},
		jobStartedAt: map[string]time.Time{}, lastReason: map[string]string{},
	}
}

func (c *counting) step(id string) *StepRow {
	row, ok := c.steps[id]
	if !ok {
		row = &StepRow{ID: id, Outcome: "running"}
		c.steps[id] = row
		c.stepOrder = append(c.stepOrder, id)
	}
	return row
}

func (c *counting) failure(reason string) *FailedRow {
	reason = cmp.Or(reason, "unknown") // a retry or triage whose step_end the journal lost
	row, ok := c.failures[reason]
	if !ok {
		row = &FailedRow{Type: reason, Name: c.failureNames[reason]}
		c.failures[reason] = row
	}
	return row
}

func (c *counting) add(event map[string]any) {
	rep := c.rep
	stepID, at := text(event, "step"), eventTime(event)
	switch text(event, "type") {
	case rundir.EventStepStart:
		row := c.step(stepID)
		row.Kind, row.FixOf = text(event, "kind"), text(event, "fix_of")
		row.Attempts++
		row.Outcome = "running"
		c.startedAt[stepID] = at
	case rundir.EventStepEnd:
		row := c.step(stepID)
		if started, ok := c.startedAt[stepID]; ok {
			row.Seconds += at.Sub(started).Seconds()
			delete(c.startedAt, stepID)
		}
		if flag(event, "ok") {
			row.Outcome, row.Reason = "ok", ""
			return
		}
		reason := text(event, "reason")
		row.Outcome, row.Reason = "failed", reason
		c.lastReason[stepID] = reason
		c.failure(reason).Failures++
	case rundir.EventRetry:
		c.step(stepID).Retries++
		c.failure(c.lastReason[stepID]).Retries++
	case rundir.EventTriage:
		c.step(stepID).Triage++
		c.failure(c.lastReason[stepID]).Triage++
	case rundir.EventEscalation:
		reason := text(event, "reason")
		c.failure(reason).Escalations++
		c.noteIncident(reason, text(event, "incident"))
	case rundir.EventRunEnd:
		rep.Reason = text(event, "reason")
		c.noteIncident(rep.Reason, text(event, "incident"))
	case rundir.EventNudge:
		c.step(stepID).Nudges++
		rep.Model.Nudges++
	case rundir.EventModelCall:
		rep.Model.Requests++
	case rundir.EventModelResult:
		row := c.step(stepID)
		in, out := number(event, "tokens_in"), number(event, "tokens_out")
		row.ModelCalls++
		row.TokensIn += in
		row.TokensOut += out
		rep.Model.Calls++
		rep.Model.TokensIn += in
		rep.Model.TokensOut += out
		rep.Time.ModelSeconds += float64(number(event, "model_ms")) / 1000
	case rundir.EventMCPCall:
		rep.Model.MCPCalls++
	case rundir.EventCommandEnd:
		rep.Time.JobSeconds += float64(number(event, "duration_ms")) / 1000
	case rundir.EventJobStart:
		c.jobStartedAt[stepID] = at
	case rundir.EventJobEnd:
		if started, ok := c.jobStartedAt[stepID]; ok {
			rep.Time.JobSeconds += at.Sub(started).Seconds()
			delete(c.jobStartedAt, stepID)
		}
	case rundir.EventJudgeRound:
		rep.Judge.Rounds++
	case rundir.EventVerdict:
		rep.Judge.Verdicts = append(rep.Judge.Verdicts, VerdictRow{Round: number(event, "round"), Verdict: text(event, "verdict"), Fixes: text(event, "fixes")})
	case rundir.EventFixesApplied:
		rep.Judge.FixRounds++
		rep.Judge.FixEdits += number(event, "edits")
	case rundir.EventWarning:
		rep.Warnings++
	case rundir.EventResume:
		rep.Unattended = false
	}
}

// noteIncident counts an incident file once per failure type: an escalation and the run_end
// that follows it name the same one.
func (c *counting) noteIncident(reason, path string) {
	if path == "" {
		return
	}
	if c.incidents[reason] == nil {
		c.incidents[reason] = map[string]bool{}
	}
	if !c.incidents[reason][path] {
		c.incidents[reason][path] = true
		c.failure(reason).Incidents++
	}
}

// finish completes the totals that need the whole journal and orders the rows.
func (c *counting) finish(now time.Time) {
	rep := c.rep
	end := now
	if rep.EndedAt != nil {
		end = *rep.EndedAt
	}
	rep.Time.WallSeconds = end.Sub(rep.StartedAt).Seconds()
	// A job still running (or one the run died in) counts up to the end of the wall time.
	for _, started := range c.jobStartedAt {
		rep.Time.JobSeconds += end.Sub(started).Seconds()
	}
	for _, id := range c.stepOrder {
		rep.Steps = append(rep.Steps, *c.steps[id])
	}
	for _, row := range c.failures {
		rep.Failures = append(rep.Failures, *row)
	}
	slices.SortFunc(rep.Failures, func(a, b FailedRow) int { return cmp.Compare(a.Type, b.Type) })
}
