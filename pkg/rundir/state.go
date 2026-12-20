package rundir

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/sandbox"
)

// Status is where a run stands.
type Status string

// The run statuses (design.md §9).
const (
	StatusRunning    Status = "running"
	StatusWaitingJob Status = "waiting_job"
	StatusEscalated  Status = "escalated"
	StatusStopped    Status = "stopped"
	StatusDone       Status = "done"
	StatusFailed     Status = "failed"
)

// Finished reports whether the run can never be resumed.
func (s Status) Finished() bool { return s == StatusDone || s == StatusFailed }

// StepCounters are the per-step counters of design.md §5 (limits).
type StepCounters struct {
	// Attempts is how many times the step was started; the next attempt has number Attempts+1
	// and names the step's log and exit files.
	Attempts    int `json:"attempts"`
	Retries     int `json:"retries"`
	TriageCalls int `json:"triage_calls"`
}

// JobPhase is how far the launch handshake of a job got (design.md §5).
type JobPhase string

// The phases of a job, in order. In JobLaunching and JobStarted the go file was never created,
// so the command never ran (JobLaunching has no PID recorded: the wrapper may or may not
// exist). JobReleasing is saved before the go file is created: from then on the command may
// have run, so a resume must never start a second job. JobRunning is saved once the go file is
// durable.
const (
	JobLaunching JobPhase = "launching"
	JobStarted   JobPhase = "started"
	JobReleasing JobPhase = "releasing"
	JobRunning   JobPhase = "running"
)

// JobState is the long job a run waits for; it is what a resume re-attaches to.
type JobState struct {
	execx.Job
	Phase    JobPhase `json:"phase"`
	StepID   string   `json:"step_id"`
	Attempt  int      `json:"attempt"`
	LogPath  string   `json:"log_path"`
	ExitPath string   `json:"exit_path"`
	// GoPath is the file whose existence releases the wrapper to start the command.
	GoPath string `json:"go_path"`
	// Abort is the failure reason of a job the engine decided to stop (fail pattern, timeout,
	// stale); AbortDetail says why. It is written before the wrapper is signalled and wins over
	// whatever the job does afterwards, also across a resume.
	Abort       string `json:"abort,omitempty"`
	AbortDetail string `json:"abort_detail,omitempty"`
	// BaselineID is the status id seen before the start (design.md §5, fresh results).
	BaselineID string `json:"baseline_id"`
}

// SandboxState is a run's bookkeeping of its containers (design.md §14).
type SandboxState struct {
	// Owner is the random id of this run in container names and labels.
	Owner string `json:"owner"`
	// Images maps each image reference the sheet uses to the image id it had at the start of the
	// run; containers are created from the id.
	Images map[string]string `json:"images"`
	// Repository is the git repository found at the start of the run; the harness's own git is
	// pinned to it (empty: there was none, and git finds none).
	Repository sandbox.Repository `json:"repository"`
	// Container is the attempt whose container may still exist; nil once it is removed.
	Container *sandbox.Attempt `json:"container,omitempty"`
}

// JudgeWait is the judge round a run waits for a verdict of (judge mode stop): the step, the
// number of the round, its folder judge/round-<n> (with request.md) and the folder the verdict
// is read from, which is the round folder unless judge.verdict_dir says otherwise.
type JudgeWait struct {
	StepID     string `json:"step_id"`
	Round      int    `json:"round"`
	Dir        string `json:"dir"`
	VerdictDir string `json:"verdict_dir"`
}

// State is state.json: everything needed to resume a run.
type State struct {
	RunID     string `json:"run_id"`
	SheetPath string `json:"sheet_path"`
	// SheetHash is the SHA-256 of the sheet file; a resume refuses a changed sheet.
	SheetHash string `json:"sheet_hash"`
	// Vars are the effective variables (sheet vars with the --var overrides of the start) and
	// ConfigHash is the hash of the effective config; a resume must see the same (design.md §5).
	Vars map[string]string `json:"vars"`
	// LiteralVars names the Vars an untrusted caller gave; a regex gets them quoted.
	LiteralVars []string `json:"literal_vars,omitempty"`
	ConfigHash  string   `json:"config_hash"`
	Status      Status   `json:"status"`
	// Step is the index of the current step in the sheet and StepID its id ("" once Step is past
	// the last step). Both change in one SaveState, so the cursor is always coherent; the
	// attempt number is in Counters, saved with it.
	Step   int    `json:"step"`
	StepID string `json:"step_id"`
	// Steps is the number of steps the sheet had when the run started (0 for a run made before
	// it was recorded, or one that has not saved its state yet).
	Steps int `json:"steps,omitempty"`
	// Counters are by step id.
	Counters map[string]StepCounters `json:"counters"`
	Captured map[string]string       `json:"captured"`
	Job      *JobState               `json:"job,omitempty"`
	// Sandbox is set when the run's commands run in containers.
	Sandbox *SandboxState `json:"sandbox,omitempty"`
	// Parent and Followup are run ids of the chain of design.md §5 (apply_fixes).
	Parent   string `json:"parent,omitempty"`
	Followup string `json:"followup,omitempty"`
	// JudgeRound is the number of judge rounds started; each has the folder judge/round-<n>.
	JudgeRound int `json:"judge_round"`
	// JudgeWait is set while the run waits for a verdict a person (or a tool) puts into the round
	// folder.
	JudgeWait *JudgeWait `json:"judge_wait,omitempty"`
	// PendingFixes is the fix list of the last verdict that asked for changes: the path of its
	// fixes.json. The next apply_fixes step without a `fixes` path applies it.
	PendingFixes string     `json:"pending_fixes,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
	Version      string     `json:"version"`
}

// maxStateBytes is the largest state.json LoadState reads; the engine's own is far smaller.
const maxStateBytes = 4 << 20

// LoadState reads state.json.
func (r *Run) LoadState() (*State, error) {
	content, err := ReadRegularFile(r.Path(stateFile), maxStateBytes)
	if err != nil {
		return nil, fmt.Errorf("read state of run %s: %w", r.ID, err)
	}
	var state State
	if err := json.Unmarshal(content, &state); err != nil {
		return nil, fmt.Errorf("state of run %s: %w", r.ID, err)
	}
	if state.Counters == nil {
		state.Counters = map[string]StepCounters{}
	}
	if state.Captured == nil {
		state.Captured = map[string]string{}
	}
	return &state, nil
}

// HasState reports whether the run already has a state.json, that is, was started.
func (r *Run) HasState() bool {
	_, err := os.Stat(r.Path(stateFile))
	return !errors.Is(err, os.ErrNotExist)
}

// SaveState writes state.json atomically.
func (r *Run) SaveState(state *State) error {
	content, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomically(r.Path(stateFile), append(content, '\n'), 0o600)
}
