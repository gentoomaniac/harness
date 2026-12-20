// Package engine runs a run sheet step by step (design.md §5): it starts the commands, waits
// for long jobs, checks every result against the real output and counts every limit. Success
// is decided by `expect` only; a model, when there is one (Triager), only advises after a
// failure.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"time"

	"github.com/gentoomaniac/harness/pkg/agent"
	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/mcpclient"
	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/pathguard"
	"github.com/gentoomaniac/harness/pkg/report"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/sandbox"
)

const (
	// defaultAliveInterval is how often a resumed run checks that its job still lives.
	defaultAliveInterval = 3 * time.Second
	// defaultJobKillGrace is how long a stopped job's wrapper gets to end after SIGTERM before it
	// is killed. The wrapper itself escalates to SIGKILL for the job's group after 10 s, so this
	// only matters for a wrapper that does not react.
	defaultJobKillGrace = 30 * time.Second
	// defaultJobGoTimeout is how long a job's wrapper waits for its go file.
	defaultJobGoTimeout = 30 * time.Second
)

// Clock is the engine's time; tests replace it to avoid real waits.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Options is everything an Engine needs.
type Options struct {
	Config *config.Config
	Sheet  *runsheet.Sheet
	// SheetPath is the sheet file; its hash is stored in state.json and checked on resume.
	SheetPath string
	// ConfigPath is the harness.toml the config was loaded from (empty if there was none); no
	// fix list or model edit may change it.
	ConfigPath string
	// Vars override the sheet's own vars (--var).
	Vars map[string]string
	// LiteralVars names the Vars that came from an untrusted caller: they are quoted where a
	// step uses them as a regex, like captured values (runsheet.Expand).
	LiteralVars []string
	// Run is the run folder, made by rundir.Create (Run) or opened with rundir.Open (Resume).
	Run *rundir.Run
	// Version is the harness build, recorded in state.json.
	Version string
	// Self is the binary that implements the `_job` wrapper; empty means this binary.
	Self string
	// JobEnv entries ("KEY=value") are added to the environment of long jobs; tests use it
	// to make their own binary act as the wrapper.
	JobEnv []string
	// Model answers the model calls: triage after a failed step and edit_from_words steps. Nil
	// means no model: a failed step goes straight to its on_fail handling and a sheet with an
	// edit_from_words step is refused.
	Model model.Client
	// Triage replaces the model-backed triage; tests use it to give fixed answers.
	Triage Triager
	// Parent is the run this one is the follow-up of (apply_fixes `then`); the judge rounds
	// of the parent count against this run's limit too.
	Parent string
	// StartFollowup starts the follow-up run of an apply_fixes `then`: the run folder is made
	// and linked already, it only has to be driven, normally by a background process of the
	// CLI. A sheet with a `then` needs it.
	StartFollowup func(ctx context.Context, followup Followup) error
	// SandboxRunner runs podman for the sandbox; nil means the podman of PATH. Tests give a fake.
	SandboxRunner sandbox.Runner
	// SandboxLabels are extra `key=value` labels of every container (tests add harness.test=1).
	SandboxLabels []string
	// Clock is the time source; nil means real time.
	Clock Clock
	// AliveInterval is how often a job without a waiter (after a resume) is checked; default 3s.
	AliveInterval time.Duration
	// JobKillGrace is how long a job the engine stops may take to end after SIGTERM before its
	// wrapper gets SIGKILL; default 30s.
	JobKillGrace time.Duration
	// JobGoTimeout is how long a job's wrapper waits for its go file; default 30s.
	JobGoTimeout time.Duration
}

// Followup is the run an apply_fixes `then` starts.
type Followup struct {
	// Sheet is the path of the follow-up run sheet.
	Sheet string
	// Run is the new run's folder; the parent is Parent.
	Run    *rundir.Run
	Parent string
}

// Outcome is how a run ended; design.md §11 maps it to the exit code.
type Outcome struct {
	// Status is done, stopped or escalated.
	Status rundir.Status
	// Reason is the failure type of the step that ended the run (empty when done).
	Reason string
	// Incident is the path of the incident file (empty when done).
	Incident string
	// Followup is the id of the run an apply_fixes `then` started, if it did.
	Followup string
}

// ExitCode is 0 for done, 2 for stopped (on_fail: stop) and 3 for escalated.
func (o Outcome) ExitCode() int {
	switch o.Status {
	case rundir.StatusDone:
		return 0
	case rundir.StatusStopped:
		return 2
	default:
		return 3
	}
}

// Engine drives one run. Use New, then Run or Resume, once.
type Engine struct {
	opts          Options
	run           *rundir.Run
	policy        *execx.Policy
	guard         *pathguard.Guard
	vars          map[string]string
	configHash    string
	workDir       string
	clock         Clock
	aliveInterval time.Duration
	jobKillGrace  time.Duration
	jobGoTimeout  time.Duration

	// agent makes the model calls; nil without a model.
	agent *agent.Agent
	// mcp connects to the MCP servers of the config when a model call needs one.
	mcp *mcpclient.Manager
	// triager judges failed steps; nil means no triage.
	triager Triager
	// previousResult is the last output line of the step that passed last; the model is told it.
	// A resumed run starts without one.
	previousResult string

	state *rundir.State
	// workspaceLock is the lock of the workspace's containers, held while the run is driven
	// with the sandbox on (admission.go); nil otherwise.
	workspaceLock *rundir.WorkspaceLock
	// hooks lets tests stop the engine at chosen points, as a crash would.
	hooks testHooks
}

// testHooks are called by the engine at points where a crash is interesting; tests set them to
// return an error, which ends the run there without any cleanup. All are nil in production.
type testHooks struct {
	// afterLaunchStage is called after each stage of the job launch handshake: "launching" (the
	// launch is in the state), "started" (the wrapper runs, its PID is not saved), "recorded"
	// (the PID is saved), "releasing" (the state says the release is under way, the go file does
	// not exist yet) "released" (the go file exists, the state does not say `running` yet) and "running" (the state says so).
	afterLaunchStage func(stage string) error
	// afterContainerPhase is called after each phase of a container's launch is saved
	// (sandbox.Phase); its error ends the run there, as a crash would. tuneLifecycle changes the
	// container lifecycle before it is used (fake cgroup folders).
	afterContainerPhase func(sandbox.Phase) error
	tuneLifecycle       func(*sandbox.Lifecycle)
	// beforeAbortSignal is called after an abort verdict is saved and before the wrapper is
	// signalled.
	beforeAbortSignal func() error
	// afterFixStage is called after each stage of an apply_fixes step: the phases of
	// fixtxn.go ("applying", "applied", ...), "wrote <file>" after each file of the exact
	// edits, and "followup recorded" and "followup started" around the start of the follow-up. Its error ends the run there, as a crash would.
	afterFixStage func(stage string) error
	// afterDirSync is called with each folder startFixTxn fsynced.
	afterDirSync func(folder string)
	// failFixWrite is called after each file of the exact edits was written; its error makes
	// the write fail like a full disk would: the step rolls back, nothing crashes.
	failFixWrite func(rel string) error
}

// New checks the options and sheet. A sheet with a kind this engine does not run yet is
// rejected, so a run never fails halfway for that reason.
func New(opts Options) (*Engine, error) {
	for _, step := range opts.Sheet.Steps {
		switch step.Kind {
		case runsheet.KindCommand, runsheet.KindLongCommand, runsheet.KindEdit, runsheet.KindCommit:
		case runsheet.KindJudge:
		case runsheet.KindApplyFixes:
			if step.Then != "" && opts.StartFollowup == nil {
				return nil, fmt.Errorf("step %s: `then` needs a way to start the follow-up run, and none is given", step.ID)
			}
		case runsheet.KindEditFromWords:
			if opts.Model == nil {
				return nil, fmt.Errorf("step %s: kind %s needs a model, and none is configured", step.ID, step.Kind)
			}
		default:
			return nil, fmt.Errorf("step %s: kind %s is not supported yet", step.ID, step.Kind)
		}
	}
	policy, err := execx.NewPolicy(opts.Config.Commands.Allow)
	if err != nil {
		return nil, err
	}
	guard, err := pathguard.New(opts.Config.Workspace.Root, opts.Config.Workspace.Deny)
	if err != nil {
		return nil, err
	}
	vars := maps.Clone(opts.Sheet.Vars)
	if vars == nil {
		vars = map[string]string{}
	}
	maps.Copy(vars, opts.Vars)
	config, err := json.Marshal(opts.Config)
	if err != nil {
		return nil, fmt.Errorf("hash the config: %w", err)
	}
	configSum := sha256.Sum256(config)
	e := &Engine{
		opts: opts, run: opts.Run, policy: policy, guard: guard, vars: vars,
		configHash: hex.EncodeToString(configSum[:]),
		workDir:    opts.Config.Workspace.WorkDir(), clock: opts.Clock, aliveInterval: opts.AliveInterval,
		jobKillGrace: opts.JobKillGrace, jobGoTimeout: opts.JobGoTimeout,
	}
	if err := e.protectOwnFiles(); err != nil {
		return nil, err
	}
	e.mcp = mcpclient.New(opts.Config.MCP.Servers, e.workDir, opts.Config.MCP.CallTimeout.Std())
	for _, step := range opts.Sheet.Steps {
		if err := e.mcp.Check(step.ModelTools); err != nil {
			return nil, fmt.Errorf("step %s: %w", step.ID, err)
		}
	}
	if opts.Model != nil {
		limits := opts.Config.Limits
		e.agent = &agent.Agent{
			Client: opts.Model, RunDir: opts.Run, Options: model.Options{Temperature: opts.Config.Model.Temperature, Seed: opts.Config.Model.Seed},
			Limits: agent.Limits{
				Nudges: limits.Nudges, ToolRounds: limits.ToolRounds,
				ToolCallsPerResponse: limits.ToolCallsPerResponse, ToolCalls: limits.ToolCalls, Timeout: limits.ModelCallTimeout.Std(),
				OutputLines: limits.OutputLines, OutputBytes: limits.OutputBytes,
			},
		}
		e.triager = modelTriager{engine: e}
	}
	if opts.Triage != nil {
		e.triager = opts.Triage
	}
	if e.clock == nil {
		e.clock = realClock{}
	}
	if e.aliveInterval == 0 {
		e.aliveInterval = defaultAliveInterval
	}
	if e.jobKillGrace == 0 {
		e.jobKillGrace = defaultJobKillGrace
	}
	if e.jobGoTimeout == 0 {
		e.jobGoTimeout = defaultJobGoTimeout
	}
	return e, nil
}

// Run starts the sheet from its first step. The run folder must be new.
func (e *Engine) Run(ctx context.Context) (Outcome, error) {
	if err := e.run.Lock(); err != nil {
		return Outcome{}, err
	}
	defer e.run.Unlock()
	defer e.guard.Close() // the root fd the file tools opened
	defer e.mcp.Close()   // the MCP servers this run started
	// Only under the lock: before it, a second process that is about to start the same run could
	// pass this check too.
	if e.run.HasState() {
		return Outcome{}, fmt.Errorf("run %s was already started; resume it instead", e.run.ID)
	}
	if err := e.takeWorkspace(); err != nil {
		return Outcome{}, err
	}
	defer e.workspaceLock.Unlock()
	if err := e.admitOtherRuns(ctx); err != nil {
		return Outcome{}, err
	}
	hash, err := e.sheetHash()
	if err != nil {
		return Outcome{}, err
	}
	e.state = &rundir.State{
		RunID: e.run.ID, SheetPath: e.opts.SheetPath, SheetHash: hash, Vars: maps.Clone(e.vars), LiteralVars: e.opts.LiteralVars, ConfigHash: e.configHash,
		Status: rundir.StatusRunning, Step: 0, StepID: e.stepIDAt(0), Steps: len(e.opts.Sheet.Steps),
		Counters: map[string]rundir.StepCounters{}, Captured: map[string]string{},
		StartedAt: e.clock.Now(), Version: e.opts.Version, Parent: e.opts.Parent,
	}
	if e.opts.Parent != "" {
		parent, err := e.openRun(e.opts.Parent)
		if err != nil {
			return Outcome{}, fmt.Errorf("parent run: %w", err)
		}
		parentState, err := parent.LoadState()
		if err != nil {
			return Outcome{}, err
		}
		e.state.JudgeRound = parentState.JudgeRound // one limit for the whole chain
	}
	if err := e.startSandbox(ctx); err != nil {
		return Outcome{}, err
	}
	if err := e.save(); err != nil {
		return Outcome{}, err
	}
	if err := e.event(rundir.EventRunStart, "", 0, map[string]any{
		"sheet": e.opts.SheetPath, "sheet_hash": hash, "version": e.opts.Version, "steps": len(e.opts.Sheet.Steps),
	}); err != nil {
		return Outcome{}, err
	}
	return e.drive(ctx)
}

// Resume continues a run that was interrupted, stopped or escalated: it re-attaches to the job
// the state records, or runs the current step again from its start. Finished runs, runs whose
// sheet file or config changed, and runs resumed with other --var values are refused: the run
// uses the variables it started with.
func (e *Engine) Resume(ctx context.Context) (Outcome, error) {
	if err := e.run.Lock(); err != nil {
		return Outcome{}, err
	}
	defer e.run.Unlock()
	defer e.guard.Close() // the root fd the file tools opened
	defer e.mcp.Close()   // the MCP servers this run started
	// The reconcile below needs the workspace lock whenever the run recorded containers, even
	// with the sandbox turned off since.
	if e.sandboxOn() || e.recordedContainers() {
		if err := e.lockWorkspace(); err != nil {
			return Outcome{}, err
		}
		defer e.workspaceLock.Unlock()
	}
	// What an earlier process of this run left running goes first, before any refusal below
	// could end this one with a container still there.
	if err := e.reconcileEarlier(ctx); err != nil {
		return Outcome{}, err
	}
	if err := e.admitOtherRuns(ctx); err != nil {
		return Outcome{}, err
	}
	state, err := e.checkResumable()
	if err != nil {
		return Outcome{}, err
	}
	if e.sandboxOn() && state.Sandbox == nil {
		return Outcome{}, fmt.Errorf("run %s started without the sandbox; start a new run", e.run.ID)
	}
	e.vars = state.Vars
	e.opts.LiteralVars = state.LiteralVars
	e.state = state
	if err := e.repairJournal(); err != nil {
		return Outcome{}, err
	}
	if err := e.event(rundir.EventResume, state.StepID, 0, map[string]any{"from_status": state.Status, "job": state.Job != nil}); err != nil {
		return Outcome{}, err
	}
	if state.Job == nil {
		e.state.Status = rundir.StatusRunning
	}
	e.state.EndedAt = nil
	if err := e.save(); err != nil {
		return Outcome{}, err
	}
	return e.drive(ctx)
}

// ReconcileContainers does the first thing Resume does, under the same locks and nothing else: it
// removes what an earlier process of this run left running. A caller that may refuse a resume
// before it gets to Resume (a sheet that changed, a run that is finished) calls it first, so the
// refusal leaves no container behind.
func (e *Engine) ReconcileContainers(ctx context.Context) error {
	if !e.sandboxOn() && !e.recordedContainers() {
		return nil
	}
	if err := e.run.Lock(); err != nil {
		return err
	}
	defer e.run.Unlock()
	if err := e.lockWorkspace(); err != nil {
		return err
	}
	defer e.workspaceLock.Unlock()
	return e.reconcileEarlier(ctx)
}

// recordedContainers says whether the run's saved state records sandbox bookkeeping, so that
// its containers are cleaned up even if the sandbox has been turned off since.
func (e *Engine) recordedContainers() bool {
	state, err := e.run.LoadState()
	return err == nil && state.Sandbox != nil
}

// reconcileEarlier loads the run's state and removes the containers it records. The caller holds
// the run and the workspace lock.
func (e *Engine) reconcileEarlier(ctx context.Context) error {
	earlier, err := e.run.LoadState()
	if err != nil {
		return err
	}
	if !e.sandboxOn() && earlier.Sandbox == nil {
		return nil
	}
	e.state = earlier
	return e.reconcileOwnContainers(ctx)
}

// CheckResume says whether Resume would take up the run, as far as it can be known without the
// run lock: the run is not finished and its sheet, config, variables and cursor are the ones it
// started with. A process that detaches a resume asks first, so it can tell the caller a refusal
// itself. The answer is only as good as the moment: Resume checks again under the lock.
func (e *Engine) CheckResume() error {
	if e.sandboxOn() && rundir.WorkspaceLocked(e.opts.Config.Workspace.Root) {
		return errors.New("another harness process uses containers in this workspace (harness/workspace.lock is held); one run at a time")
	}
	_, err := e.checkResumable()
	return err
}

// checkResumable returns the run's state if the run can be resumed with this engine.
func (e *Engine) checkResumable() (*rundir.State, error) {
	state, err := e.run.LoadState()
	if err != nil {
		return nil, err
	}
	if state.Status.Finished() {
		return nil, fmt.Errorf("run %s is %s and cannot be resumed; start a new run", e.run.ID, state.Status)
	}
	hash, err := e.sheetHash()
	if err != nil {
		return nil, err
	}
	if hash != state.SheetHash {
		return nil, fmt.Errorf("the sheet %s changed since run %s started; resuming would mix two sheets", e.opts.SheetPath, e.run.ID)
	}
	if e.configHash != state.ConfigHash {
		return nil, fmt.Errorf("the config changed since run %s started; resuming would mix two configs", e.run.ID)
	}
	if len(e.opts.Vars) > 0 && !maps.Equal(e.vars, state.Vars) {
		return nil, fmt.Errorf("the --var values differ from the ones run %s started with; a resume uses the stored values (leave --var out)", e.run.ID)
	}
	if state.Step > len(e.opts.Sheet.Steps) || state.StepID != e.stepIDAt(state.Step) {
		return nil, fmt.Errorf("run %s: step %d is not %q in this sheet", e.run.ID, state.Step, state.StepID)
	}
	return state, nil
}

// repairJournal cuts a torn last line off events.jsonl (a crash in the middle of an append)
// and says so in the journal.
func (e *Engine) repairJournal() error {
	dropped, err := e.run.RepairEvents()
	if err != nil {
		return fmt.Errorf("repair events.jsonl: %w", err)
	}
	if dropped == 0 {
		return nil
	}
	return e.event(rundir.EventJournalRepaired, "", 0, map[string]any{"dropped_bytes": dropped})
}

func (e *Engine) sheetHash() (string, error) {
	content, err := os.ReadFile(e.opts.SheetPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), nil
}

// stepIDAt is the id of the step at index, or "" past the last step.
func (e *Engine) stepIDAt(index int) string {
	if index >= len(e.opts.Sheet.Steps) {
		return ""
	}
	return e.opts.Sheet.Steps[index].ID
}

// drive runs the steps from the current one until the sheet is done or a step ends the run. A
// cursor past the last step (all steps passed, the end not yet recorded) just finishes the run.
// A cancelled context returns its error and leaves the state as it was written: a waiting job
// keeps `waiting_job`, so a later Resume can re-attach.
func (e *Engine) drive(ctx context.Context) (Outcome, error) {
	for e.state.Step < len(e.opts.Sheet.Steps) {
		outcome, err := e.runStep(ctx, e.opts.Sheet.Steps[e.state.Step])
		if err != nil {
			return Outcome{}, err
		}
		if outcome != nil {
			return *outcome, nil
		}
		// What the step left (captured values, no job) and the next cursor go out in one write.
		e.state.Step++
		e.state.StepID = e.stepIDAt(e.state.Step)
		if err := e.save(); err != nil {
			return Outcome{}, err
		}
	}
	if e.state.PendingFixes != "" {
		return e.escalateUnappliedFixes()
	}
	return e.finish(Outcome{Status: rundir.StatusDone, Followup: e.state.Followup})
}

// openRun opens a run of this workspace by id.
func (e *Engine) openRun(id string) (*rundir.Run, error) {
	return rundir.Open(e.opts.Config.Workspace.Root, e.opts.Config.Workspace.Deny, id)
}

// escalateUnappliedFixes ends a run whose steps all passed but whose last verdict asked for
// changes that no apply_fixes step applied: "done" would claim a result the judge rejected.
func (e *Engine) escalateUnappliedFixes() (Outcome, error) {
	end := runsheet.Step{ID: "end", Title: "the end of the run", Kind: "end", OnFail: runsheet.OnFailEscalate}
	outcome, err := e.giveUp(end, 0, failed("end of the run", ReasonFixesNotApplied, unappliedFixesMessage(e.state.PendingFixes)), "")
	if err != nil {
		return Outcome{}, err
	}
	return *outcome, nil
}

// unappliedFixesMessage says what to do about the fix list of a verdict that nobody applied.
func unappliedFixesMessage(fixes string) string {
	return fmt.Sprintf("the judge asked for changes (fix list %s) and no apply_fixes step applied them; the run cannot end done or ask for another verdict. Add an apply_fixes step after the judge step, or apply the fixes by hand and start a new run", fixes)
}

// finish records the end of the run.
func (e *Engine) finish(outcome Outcome) (Outcome, error) {
	now := e.clock.Now()
	e.state.Status = outcome.Status
	e.state.EndedAt = &now
	e.state.Job = nil
	if err := e.save(); err != nil {
		return Outcome{}, err
	}
	if err := e.event(rundir.EventRunEnd, "", 0, map[string]any{"status": outcome.Status, "reason": outcome.Reason, "incident": outcome.Incident}); err != nil {
		return Outcome{}, err
	}
	e.writeReport()
	return outcome, nil
}

// writeReport stores report.md of the ended run. The run is over whatever happens here, so a
// failure is a warning in the journal, not an error of the run.
func (e *Engine) writeReport() {
	rep, err := report.Build(context.Background(), e.run, e.opts.Sheet.Report.FailureNames, e.clock.Now())
	if err == nil {
		err = report.Write(e.run, rep)
	}
	if err != nil {
		_ = e.event(rundir.EventWarning, "", 0, map[string]any{"message": "report.md was not written: " + err.Error()})
	}
}

// save writes state.json. Every caller stops the run on an error: a run that cannot record
// where it is must not do the next thing (design.md §5, checkpoints before side effects).
func (e *Engine) save() error {
	if err := e.run.SaveState(e.state); err != nil {
		return fmt.Errorf("write state.json: %w", err)
	}
	return nil
}

// event appends to events.jsonl; see save for the error.
func (e *Engine) event(eventType, stepID string, attempt int, fields map[string]any) error {
	err := e.run.AppendEvent(rundir.Event{Time: e.clock.Now(), Type: eventType, Step: stepID, Attempt: attempt, Fields: fields})
	if err != nil {
		return fmt.Errorf("write events.jsonl: %w", err)
	}
	return nil
}

// counters returns the counters of a step; update them with setCounters.
func (e *Engine) counters(stepID string) rundir.StepCounters { return e.state.Counters[stepID] }

func (e *Engine) setCounters(stepID string, counters rundir.StepCounters) error {
	e.state.Counters[stepID] = counters
	return e.save()
}

// artifactPath is the path of a file of one attempt in outputs/, checked to lie there.
func (e *Engine) artifactPath(stepID string, attempt int, ext string) (string, error) {
	path := e.run.OutputPath(stepID, attempt, ext)
	if err := e.run.CheckIn("outputs", path); err != nil {
		return "", err
	}
	return path, nil
}
