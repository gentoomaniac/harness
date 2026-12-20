// Package report builds report.md of a run (R11, design.md §9): what happened, what the harness
// had to catch, what the model cost, in one format for every sheet and model, so runs can be
// compared. It reads state.json and streams events.jsonl; it changes nothing but report.md.
package report

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/gentoomaniac/harness/pkg/pathguard"
	"github.com/gentoomaniac/harness/pkg/rundir"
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
	// Unattended is "yes" when nobody had to resume the run or hand in a verdict (no resume
	// event), "no" when somebody had, and "unknown" when the journal is incomplete and shows no
	// resume.
	Unattended string `json:"unattended"`
	// Incomplete says why the journal cannot be trusted to be whole (lines that could not be
	// read, no run_end for an ended run); every count is then a lower bound. Empty if whole.
	Incomplete string `json:"incomplete,omitempty"`
	// Omitted counts what the caps below left out of the lists; the totals still include it.
	Omitted Omitted `json:"omitted"`
	// FailureNamesNote says why the sheet's failure names are not shown, if they are not.
	FailureNamesNote string `json:"failure_names_note,omitempty"`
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

// The caps on what a report keeps in memory and prints, however long the journal is.
const (
	maxSteps        = 500
	maxIncidents    = 100
	maxVerdicts     = 50 // the first 49 and the latest
	maxFailureTypes = 64
)

// Omitted counts, per list, the records beyond the caps (design.md §9). Steps counts the step
// starts of steps that got no row; FailureEvents the counts of failure types that got no row.
type Omitted struct {
	Steps         int `json:"steps,omitempty"`
	Incidents     int `json:"incidents,omitempty"`
	Verdicts      int `json:"verdicts,omitempty"`
	FailureEvents int `json:"failure_events,omitempty"`
}

// partial reports whether the counts shown are lower bounds.
func (r *Report) partial() bool {
	return r.Incomplete != "" || r.Omitted.Steps > 0 || r.Omitted.Incidents > 0 || r.Omitted.FailureEvents > 0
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
// wall time of a run that has not ended. It stops with the error of ctx when ctx ends.
func Build(ctx context.Context, run *rundir.Run, failureNames map[string]string, now time.Time) (*Report, error) {
	state, err := run.LoadState()
	if err != nil {
		return nil, err
	}
	rep := &Report{
		RunID: run.ID, Sheet: state.SheetPath, Status: string(state.Status), Running: state.EndedAt == nil,
		StartedAt: state.StartedAt, EndedAt: state.EndedAt, Parent: state.Parent, Followup: state.Followup,
		Unattended: "yes", StepsTotal: state.Steps,
	}
	counting := newCounting(rep, failureNames)
	var truncated bool
	rep.SkippedLines, truncated, err = run.EachEvent(ctx, journalBudget, counting.add)
	if err != nil {
		return nil, err
	}
	switch {
	case truncated:
		rep.Incomplete = "the journal is longer than the report reads"
	case rep.SkippedLines > 0:
		rep.Incomplete = fmt.Sprintf("%d journal lines could not be read", rep.SkippedLines)
	case counting.jobsLost:
		rep.Incomplete = fmt.Sprintf("more than %d long jobs were running at once", maxSteps)
	case counting.events == 0:
		rep.Incomplete = "the journal is missing or empty"
	case state.EndedAt != nil && !counting.sawRunEnd:
		rep.Incomplete = "the run has ended but its journal has no run_end"
	}
	if rep.Incomplete != "" && rep.Unattended == "yes" {
		rep.Unattended = "unknown"
	}
	counting.finish(now, truncated)
	return rep, nil
}

// journalBudget is how many bytes of the journal a report reads; the engine's journals are far
// shorter. A variable so that a test can make it small.
var journalBudget int64 = 64 << 20

// maxSheetBytes is the largest sheet BuildForRun reads for the failure names.
const maxSheetBytes = 1 << 20

// BuildForRun is Build for a caller that has only the run: the sheet it started from supplies
// the failure names. The sheet path comes from state.json, so the sheet is read only if it is a
// regular file inside the run's workspace, reached without a symlink; otherwise the report has
// no failure names and says why.
func BuildForRun(ctx context.Context, run *rundir.Run, now time.Time) (*Report, error) {
	state, err := run.LoadState()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	names, sheetErr := sheetFailureNames(run, state)
	rep, err := Build(ctx, run, names, now)
	if err != nil {
		return nil, err
	}
	if sheetErr != nil {
		rep.FailureNamesNote = "the sheet's failure names are not shown: " + sheetErr.Error()
	}
	return rep, nil
}

func sheetFailureNames(run *rundir.Run, state *rundir.State) (map[string]string, error) {
	guard, err := pathguard.New(run.WorkspaceRoot(), nil)
	if err != nil {
		return nil, err
	}
	defer guard.Close()
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	rel, err := guard.RelNoSymlinks(cwd, state.SheetPath)
	if err != nil {
		return nil, err
	}
	root, err := guard.OpenRoot()
	if err != nil {
		return nil, err
	}
	file, err := pathguard.OpenBeneath(root, rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(state.SheetPath))
	}
	content, err := rundir.ReadAllBounded(file, filepath.Base(state.SheetPath), maxSheetBytes)
	if err != nil {
		return nil, err
	}
	return parseFailureNames(content)
}

// parseFailureNames reads report.failure_names and nothing else of the sheet: no validation and
// no variable expansion, which could allocate far more than the sheet's size. The path of the
// sheet comes from state.json, so the sheet is untrusted input, and the names are only labels.
func parseFailureNames(content []byte) (map[string]string, error) {
	var sheet struct {
		Report struct {
			FailureNames map[string]string `yaml:"failure_names"`
		} `yaml:"report"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(content)).Decode(&sheet); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	names := sheet.Report.FailureNames
	if len(names) > maxFailureTypes {
		return nil, fmt.Errorf("report.failure_names has %d entries, more than the %d the report reads", len(names), maxFailureTypes)
	}
	for failureType, name := range names {
		if runes := []rune(name); len(runes) > maxCellRunes {
			names[failureType] = string(runes[:maxCellRunes])
		}
	}
	return names, nil
}

// Write stores the Markdown of the report as report.md of the run.
func Write(run *rundir.Run, rep *Report) error {
	return rundir.WriteFileAtomically(run.Path("report.md"), []byte(rep.Markdown()), 0o600)
}

// stepState is a step's row with what the counting needs to build it.
type stepState struct {
	row         StepRow
	lastAttempt int
	running     bool      // an attempt started and has not ended
	startedAt   time.Time // of the running attempt: the first start if it was started again
	lastReason  string    // failure type of the last failed attempt
}

// counting folds the events of one run into a Report. Its memory is bounded by the caps, not by
// the journal: what is beyond a cap is only counted.
type counting struct {
	rep          *Report
	failureNames map[string]string
	steps        map[string]*stepState
	stepOrder    []string  // step ids in the order they first showed up
	overflowStep stepState // takes the events of steps beyond maxSteps; never shown
	// jobStarts holds the start of every long job that has not ended, by step id, so that the
	// job time counts the jobs of steps beyond maxSteps too. A journal that has more than
	// maxSteps jobs running at once is incomplete, not unbounded.
	jobStarts    map[string]time.Time
	jobsLost     bool
	failures     map[string]*FailedRow
	overflowFail FailedRow                  // takes the counts of failure types beyond maxFailureTypes; never shown
	incidents    map[string]map[string]bool // failure type -> incident paths
	incidentSeen int
	events       int
	lastSeen     time.Time // the latest event time read; where a cut journal's knowledge ends
	sawRunEnd    bool
}

func newCounting(rep *Report, failureNames map[string]string) *counting {
	return &counting{
		rep: rep, failureNames: failureNames, steps: map[string]*stepState{}, failures: map[string]*FailedRow{}, jobStarts: map[string]time.Time{},
		incidents: map[string]map[string]bool{},
	}
}

// step returns the state of a step; a step beyond the cap gets the shared overflow state.
func (c *counting) step(id string) *stepState {
	if state, ok := c.steps[id]; ok {
		return state
	}
	if len(c.steps) >= maxSteps {
		return &c.overflowStep
	}
	state := &stepState{row: StepRow{ID: id, Outcome: "running"}}
	c.steps[id] = state
	c.stepOrder = append(c.stepOrder, id)
	return state
}

func (c *counting) failure(reason string) *FailedRow {
	reason = cmp.Or(reason, "unknown") // a retry or triage whose step_end the journal lost
	if row, ok := c.failures[reason]; ok {
		return row
	}
	if len(c.failures) >= maxFailureTypes {
		c.rep.Omitted.FailureEvents++
		return &c.overflowFail
	}
	row := &FailedRow{Type: reason, Name: c.failureNames[reason]}
	c.failures[reason] = row
	return row
}

func (c *counting) add(event map[string]any) {
	rep := c.rep
	c.events++
	stepID, at, attempt := text(event, "step"), eventTime(event), number(event, "attempt")
	if at.After(c.lastSeen) {
		c.lastSeen = at
	}
	switch text(event, "type") {
	case rundir.EventStepStart:
		step := c.step(stepID)
		if step == &c.overflowStep {
			rep.Omitted.Steps++
		}
		step.row.Kind, step.row.FixOf = text(event, "kind"), text(event, "fix_of")
		// A resume that re-attaches to a running job writes the step's start again: the same
		// attempt, not a new one, and it began at the first start.
		if step.running && attempt != 0 && attempt == step.lastAttempt {
			return
		}
		step.row.Attempts++
		step.row.Outcome = "running"
		step.lastAttempt, step.running, step.startedAt = attempt, true, at
	case rundir.EventStepEnd:
		step := c.step(stepID)
		if step.running {
			step.row.Seconds += at.Sub(step.startedAt).Seconds()
			step.running = false
		}
		if flag(event, "ok") {
			step.row.Outcome, step.row.Reason = "ok", ""
			return
		}
		reason := text(event, "reason")
		step.row.Outcome, step.row.Reason, step.lastReason = "failed", reason, reason
		c.failure(reason).Failures++
	case rundir.EventRetry:
		step := c.step(stepID)
		step.row.Retries++
		c.failure(step.lastReason).Retries++
	case rundir.EventTriage:
		step := c.step(stepID)
		step.row.Triage++
		c.failure(step.lastReason).Triage++
	case rundir.EventEscalation:
		reason := text(event, "reason")
		c.failure(reason).Escalations++
		c.noteIncident(reason, text(event, "incident"))
	case rundir.EventRunEnd:
		c.sawRunEnd = true
		rep.Reason = text(event, "reason")
		c.noteIncident(rep.Reason, text(event, "incident"))
	case rundir.EventNudge:
		c.step(stepID).row.Nudges++
		rep.Model.Nudges++
	case rundir.EventModelCall:
		rep.Model.Requests++
	case rundir.EventModelResult:
		step := c.step(stepID)
		in, out := number(event, "tokens_in"), number(event, "tokens_out")
		step.row.ModelCalls++
		step.row.TokensIn += in
		step.row.TokensOut += out
		rep.Model.Calls++
		rep.Model.TokensIn += in
		rep.Model.TokensOut += out
		rep.Time.ModelSeconds += float64(number(event, "model_ms")) / 1000
	case rundir.EventMCPCall:
		rep.Model.MCPCalls++
	case rundir.EventCommandEnd:
		rep.Time.JobSeconds += float64(number(event, "duration_ms")) / 1000
	case rundir.EventJobStart:
		_, running := c.jobStarts[stepID]
		switch {
		case running: // a re-attach keeps the first start
		case len(c.jobStarts) >= maxSteps:
			c.jobsLost = true
		default:
			c.jobStarts[stepID] = at
		}
	case rundir.EventJobEnd:
		if started, running := c.jobStarts[stepID]; running {
			rep.Time.JobSeconds += at.Sub(started).Seconds()
			delete(c.jobStarts, stepID)
		}
	case rundir.EventJudgeRound:
		rep.Judge.Rounds++
	case rundir.EventVerdict:
		c.noteVerdict(VerdictRow{Round: number(event, "round"), Verdict: text(event, "verdict"), Fixes: text(event, "fixes")})
	case rundir.EventFixesApplied:
		rep.Judge.FixRounds++
		rep.Judge.FixEdits += number(event, "edits")
	case rundir.EventWarning:
		rep.Warnings++
	case rundir.EventResume:
		rep.Unattended = "no"
	}
}

// noteVerdict keeps the first maxVerdicts-1 verdicts and, in the last row, the latest one, so
// that an old approval never stands for the end of a long judge loop. A verdict of a round that
// has a row replaces it: the latest verdict of a round is the one that counts. What is
// replaced or left out is counted as omitted.
func (c *counting) noteVerdict(row VerdictRow) {
	verdicts := &c.rep.Judge.Verdicts
	switch i := slices.IndexFunc(*verdicts, func(kept VerdictRow) bool { return kept.Round == row.Round }); {
	case i >= 0:
		(*verdicts)[i] = row
		c.rep.Omitted.Verdicts++
	case len(*verdicts) < maxVerdicts:
		*verdicts = append(*verdicts, row)
	default:
		(*verdicts)[maxVerdicts-1] = row
		c.rep.Omitted.Verdicts++
	}
}

// noteIncident counts an incident file once per failure type: an escalation and the run_end
// that follows it name the same one. Beyond maxIncidents files it only counts them as omitted.
func (c *counting) noteIncident(reason, path string) {
	if path == "" || c.incidents[reason][path] {
		return
	}
	if c.incidentSeen >= maxIncidents {
		c.rep.Omitted.Incidents++
		return
	}
	if c.incidents[reason] == nil {
		c.incidents[reason] = map[string]bool{}
	}
	c.incidents[reason][path] = true
	c.incidentSeen++
	c.failure(reason).Incidents++
}

// finish completes the totals that need the whole journal and orders the rows.
func (c *counting) finish(now time.Time, truncated bool) {
	rep := c.rep
	end := now
	if rep.EndedAt != nil {
		end = *rep.EndedAt
	}
	rep.Time.WallSeconds = end.Sub(rep.StartedAt).Seconds()
	// A job still running (or one the run died in) counts up to the end of the wall time. When
	// the journal was cut, its end may be in the part not read: the job counts only up to the
	// last event read, the most that is known.
	jobEnd := end
	if truncated && !c.lastSeen.IsZero() && c.lastSeen.Before(end) {
		jobEnd = c.lastSeen
	}
	for _, started := range c.jobStarts {
		if jobEnd.After(started) {
			rep.Time.JobSeconds += jobEnd.Sub(started).Seconds()
		}
	}
	for _, id := range c.stepOrder {
		rep.Steps = append(rep.Steps, c.steps[id].row)
	}
	for _, row := range c.failures {
		rep.Failures = append(rep.Failures, *row)
	}
	slices.SortFunc(rep.Failures, func(a, b FailedRow) int { return cmp.Compare(a.Type, b.Type) })
}
