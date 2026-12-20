// Package runsheet defines run sheets (the steps the harness runs) and fix lists (what a judge
// hands back), loads them from YAML and JSON, validates them and substitutes variables.
package runsheet

import (
	"regexp"
	"time"

	"github.com/gentoomaniac/harness/pkg/expect"
)

// Kind says what the harness does in a step.
type Kind string

// The step kinds; design.md §4 says what each one does and which fields it takes.
const (
	KindCommand       Kind = "command"
	KindLongCommand   Kind = "long_command"
	KindEdit          Kind = "edit"
	KindEditFromWords Kind = "edit_from_words"
	KindCommit        Kind = "commit"
	KindReport        Kind = "report"
	KindJudge         Kind = "judge"
	KindApplyFixes    Kind = "apply_fixes"
)

// OnFail says what happens when a step fails and its retries are used up.
type OnFail string

// The on_fail values.
const (
	OnFailStop     OnFail = "stop"
	OnFailRetry    OnFail = "retry"
	OnFailEscalate OnFail = "escalate"
)

// Defaults for fields a sheet leaves out.
const (
	DefaultTimeout            = 10 * time.Minute
	DefaultLongCommandTimeout = 3 * time.Hour
	DefaultPoll               = 5 * time.Minute
	DefaultSettle             = time.Minute
)

// SandboxOff is the one value of a step's `sandbox` field.
const SandboxOff = "off"

// FailureTypes are the escalation reasons the harness reports; a sheet's
// report.failure_names may rename them.
var FailureTypes = []string{
	"expect_failed", "stale_or_not_fresh", "no_finish_step", "invalid_answer",
	"timeout", "killed", "limit", "check_failed",
	"refused", "capture_failed", "edit_failed", "commit_failed", "job_failed",
	"status_unreliable", "resource_limit", "sandbox_unavailable", "sandbox_unconfirmed", "awaiting_verdict", "judge_failed", "judge_rejected", "judge_rounds_exhausted", "fixes_not_applied", "recovery_required",
}

// Sheet is a run sheet: a named list of steps and the variables they use.
type Sheet struct {
	Name string `yaml:"name"`
	// Vars are the variables for ${name} substitution, with --var overrides already applied.
	Vars   map[string]string `yaml:"vars,omitempty"`
	Report ReportOptions     `yaml:"report,omitempty"`
	Steps  []Step            `yaml:"steps"`
}

// ReportOptions tunes report.md.
type ReportOptions struct {
	// FailureNames maps a failure type (see FailureTypes) to the sheet's own name, e.g. "F3".
	FailureNames map[string]string `yaml:"failure_names,omitempty"`
}

// CommandCheck is a command together with what its result must look like; used by `verify`
// and by the judge's `packet`.
type CommandCheck struct {
	Command string        `yaml:"command" json:"command"`
	Expect  expect.Expect `yaml:"expect,omitempty" json:"expect,omitempty"`
}

// Step is one step of a run sheet or of a step's known_fixes. One flat type serves every kind;
// validation says which fields each kind needs.
type Step struct {
	// Fields of all kinds.
	ID         string   `yaml:"id,omitempty" json:"id,omitempty"`
	Title      string   `yaml:"title,omitempty" json:"title,omitempty"`
	Kind       Kind     `yaml:"kind" json:"kind"`
	OnFail     OnFail   `yaml:"on_fail,omitempty" json:"on_fail,omitempty"`
	Retries    int      `yaml:"retries,omitempty" json:"retries,omitempty"`
	Timeout    Duration `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	ModelTools []string `yaml:"model_tools,omitempty" json:"model_tools,omitempty"`
	// KnownFixes maps a fix id to the steps (kind edit or command) a triage "fix" may apply.
	KnownFixes map[string][]Step `yaml:"known_fixes,omitempty" json:"known_fixes,omitempty"`
	// Capture maps a variable name to a regex with one group, matched against the output of a
	// command step; later steps can use the value as ${name}.
	Capture map[string]string `yaml:"capture,omitempty" json:"capture,omitempty" regex:"true"`

	// command, long_command.
	Command string        `yaml:"command,omitempty" json:"command,omitempty"`
	Expect  expect.Expect `yaml:"expect,omitempty" json:"expect,omitempty"`

	// command: where it runs (design.md §14). Sandbox "off" runs the step on the host even when
	// [sandbox] mode is on; the others replace the [sandbox] values for this step.
	Sandbox   string   `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	Image     string   `yaml:"image,omitempty" json:"image,omitempty"`
	Network   string   `yaml:"network,omitempty" json:"network,omitempty"`
	Devices   []string `yaml:"devices,omitempty" json:"devices,omitempty"`
	MemoryMax string   `yaml:"memory_max,omitempty" json:"memory_max,omitempty"`
	PidsMax   int      `yaml:"pids_max,omitempty" json:"pids_max,omitempty"`
	CPUs      float64  `yaml:"cpus,omitempty" json:"cpus,omitempty"`

	// long_command.
	Status   string          `yaml:"status,omitempty" json:"status,omitempty"`
	StatusID string          `yaml:"status_id,omitempty" json:"status_id,omitempty" regex:"true"`
	Fresh    bool            `yaml:"fresh,omitempty" json:"fresh,omitempty"`
	Done     string          `yaml:"done,omitempty" json:"done,omitempty" regex:"true"`
	Fail     expect.Patterns `yaml:"fail,omitempty" json:"fail,omitempty" regex:"true"`
	Poll     Duration        `yaml:"poll,omitempty" json:"poll,omitempty"`
	Settle   Duration        `yaml:"settle,omitempty" json:"settle,omitempty"`

	// edit.
	File   string        `yaml:"file,omitempty" json:"file,omitempty"`
	Old    string        `yaml:"old,omitempty" json:"old,omitempty"`
	New    string        `yaml:"new,omitempty" json:"new,omitempty"`
	Verify *CommandCheck `yaml:"verify,omitempty" json:"verify,omitempty"`

	// edit_from_words (also uses Verify).
	Instruction string `yaml:"instruction,omitempty" json:"instruction,omitempty"`
	Anchor      string `yaml:"anchor,omitempty" json:"anchor,omitempty"`
	// Files are the files the model may read and edit (edit_from_words) or that are
	// committed (commit).
	Files []string `yaml:"files,omitempty" json:"files,omitempty"`

	// commit.
	Message string `yaml:"message,omitempty" json:"message,omitempty"`

	// report.
	Summary bool `yaml:"summary,omitempty" json:"summary,omitempty"`

	// judge.
	Packet *CommandCheck `yaml:"packet,omitempty" json:"packet,omitempty"`
	// PacketPath is the file or folder the packet command makes; the judge is handed this path.
	PacketPath string             `yaml:"packet_path,omitempty" json:"packet_path,omitempty"`
	Checks     []expect.FileCheck `yaml:"checks,omitempty" json:"checks,omitempty"`

	// apply_fixes. Fixes is the path of a fixes.json; empty means the fix list the last judge
	// verdict brought.
	Fixes         string `yaml:"fixes,omitempty" json:"fixes,omitempty"`
	CommitMessage string `yaml:"commit_message,omitempty" json:"commit_message,omitempty"`
	Then          string `yaml:"then,omitempty" json:"then,omitempty"`

	regexes Regexes
}

// Regexes are a resolved step's compiled patterns; see Step.Regexes.
type Regexes struct {
	// Done matches the last line of the status output.
	Done *regexp.Regexp
	// Fail match per line of the status output.
	Fail []*regexp.Regexp
	// StatusID matches the last line of the status output; group 1 is the job id.
	StatusID *regexp.Regexp
	// Capture holds the capture patterns by variable name; each matches per line of the
	// command output and has one group.
	Capture map[string]*regexp.Regexp
}

// Regexes returns the compiled patterns of a step returned by Resolve (or of a step from a
// loaded Sheet, with variables replaced by placeholders: use Resolve before running it).
func (s Step) Regexes() Regexes { return s.regexes }
