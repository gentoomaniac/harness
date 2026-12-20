package engine

import (
	"context"
	"fmt"
	"maps"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// Failure types: the reasons a step fails (design.md §9). runsheet.FailureTypes lists them for
// report.failure_names.
const (
	ReasonExpectFailed  = "expect_failed"
	ReasonStale         = "stale_or_not_fresh"
	ReasonTimeout       = "timeout"
	ReasonKilled        = "killed"
	ReasonRefused       = "refused"
	ReasonCaptureFailed = "capture_failed"
	ReasonEditFailed    = "edit_failed"
	ReasonCommitFailed  = "commit_failed"
	ReasonJobFailed     = "job_failed"
	// The judge's: a verdict is awaited, the judge command or its verdict or fix list is
	// unusable, the verdict asks for changes without a fix list, no round is left, or the fix
	// list of the last verdict was never applied.
	ReasonAwaitingVerdict      = "awaiting_verdict"
	ReasonJudgeFailed          = "judge_failed"
	ReasonJudgeRejected        = "judge_rejected"
	ReasonJudgeRoundsExhausted = "judge_rounds_exhausted"
	ReasonFixesNotApplied      = "fixes_not_applied"
	// ReasonRecoveryRequired is an apply_fixes step that could not put the files back after a
	// failure: it is not retried, not triaged, and a person has to look (the backups are named).
	ReasonRecoveryRequired = "recovery_required"
	// ReasonResourceLimit is a command that hit a limit of its container (memory) or whose log
	// passed log_max; ReasonSandboxUnavailable one whose container could not be made or limited
	// as asked, so the command did not run (design.md §14).
	ReasonResourceLimit      = "resource_limit"
	ReasonSandboxUnavailable = "sandbox_unavailable"
	// ReasonSandboxUnconfirmed is a container that may still run, its end not confirmed: the
	// run stops at once, with no retry, triage or fix, since anything it did next could
	// overlap the container; `harness resume` reconciles it first.
	ReasonSandboxUnconfirmed = "sandbox_unconfirmed"
	// ReasonStatusUnreliable is a long job whose status output cannot be trusted before the start.
	ReasonStatusUnreliable = "status_unreliable"
)

// stepResult is what one attempt of a step left behind. The attempt succeeded when Reason is empty.
type stepResult struct {
	Reason string
	// Failures are the details of the failure: the expect failures, or the reason in words.
	Failures []string
	// Command is what ran, as written in the sheet after variables were expanded.
	Command string
	Output  []byte
	// FirstLinePartial means Output is only the end of the command's output, cut in the middle
	// of a line: its first line is the end of a longer one.
	FirstLinePartial bool
	// LastLine is the last non-blank line of the whole output (see lastLine).
	LastLine string
	// LogPath is the file with the full output, if there is one.
	LogPath  string
	Captured map[string]string
}

func (r stepResult) ok() bool { return r.Reason == "" }

// failed returns a failed result whose output is the reason itself, for failures that
// produced no command output (a refused command, a bad edit).
func failed(command, reason, detail string) stepResult {
	return stepResult{Reason: reason, Command: command, Failures: []string{detail}, Output: []byte(detail + "\n")}
}

// quotedValues are the values a regex gets quoted: what the steps captured, over the
// variables a caller of harness mcp gave (a captured value of the same name wins, as it does
// for any variable).
func (e *Engine) quotedValues(captured map[string]string) map[string]string {
	if len(e.opts.LiteralVars) == 0 {
		return captured
	}
	values := make(map[string]string, len(e.opts.LiteralVars)+len(captured))
	for _, name := range e.opts.LiteralVars {
		values[name] = e.vars[name]
	}
	maps.Copy(values, captured)
	return values
}

// runStep runs a step until it succeeds (nil outcome) or ends the run. It applies retries,
// triage and on_fail (design.md §5). On success the caller records the result and moves the
// cursor in one write.
func (e *Engine) runStep(ctx context.Context, step runsheet.Step) (*Outcome, error) {
	resolved, err := step.Resolve(e.vars, e.quotedValues(e.state.Captured))
	if err != nil {
		return nil, fmt.Errorf("step %s: %w", step.ID, err)
	}
	// A recorded job of this step is re-attached instead of started again.
	reattach := e.state.Job
	if reattach != nil && reattach.StepID != step.ID {
		reattach = nil
	}
	if reattach, err = e.reconcileJob(reattach); err != nil {
		return nil, err
	}
	for {
		attempt, err := e.beginAttempt(step.ID, reattach)
		if err != nil {
			return nil, err
		}
		if err := e.event(rundir.EventStepStart, step.ID, attempt, map[string]any{"kind": step.Kind, "title": step.Title}); err != nil {
			return nil, err
		}
		result, err := e.execute(ctx, resolved, attempt, reattach)
		reattach = nil
		if err != nil {
			return nil, err
		}
		if err := e.event(rundir.EventStepEnd, step.ID, attempt, map[string]any{"ok": result.ok(), "reason": result.Reason}); err != nil {
			return nil, err
		}
		e.state.Job = nil
		e.state.Status = rundir.StatusRunning
		if result.ok() {
			maps.Copy(e.state.Captured, result.Captured)
			e.previousResult = result.LastLine
			return nil, nil
		}
		if err := e.save(); err != nil {
			return nil, err
		}
		again, outcome, err := e.handleFailure(ctx, resolved, attempt, result)
		if err != nil || !again {
			return outcome, err
		}
	}
}

// beginAttempt returns the number of the attempt about to start and counts it. A re-attached
// job keeps the attempt number it started with.
func (e *Engine) beginAttempt(stepID string, reattach *rundir.JobState) (int, error) {
	counters := e.counters(stepID)
	if reattach != nil {
		return reattach.Attempt, nil
	}
	counters.Attempts++
	return counters.Attempts, e.setCounters(stepID, counters)
}

func (e *Engine) execute(ctx context.Context, step runsheet.Step, attempt int, reattach *rundir.JobState) (stepResult, error) {
	switch step.Kind {
	case runsheet.KindCommand:
		return e.runCommandStep(ctx, step, attempt)
	case runsheet.KindLongCommand:
		return e.runLongCommandStep(ctx, step, attempt, reattach)
	case runsheet.KindEdit:
		return e.runEditStep(ctx, step, attempt)
	case runsheet.KindEditFromWords:
		return e.runEditFromWordsStep(ctx, step, attempt)
	case runsheet.KindCommit:
		return e.runCommitStep(ctx, step, attempt)
	case runsheet.KindApplyFixes:
		return e.runApplyFixesStep(ctx, step, attempt)
	case runsheet.KindJudge:
		return e.runJudgeStep(ctx, step, attempt)
	}
	return stepResult{}, fmt.Errorf("step %s: kind %s is not supported yet", step.ID, step.Kind)
}

// handleFailure decides what follows a failed attempt: again=true runs the step once more;
// otherwise the run ends with the returned outcome.
func (e *Engine) handleFailure(ctx context.Context, step runsheet.Step, attempt int, result stepResult) (again bool, outcome *Outcome, err error) {
	if step.Kind == runsheet.KindJudge || result.Reason == ReasonRecoveryRequired || result.Reason == ReasonSandboxUnconfirmed {
		// A failed check is never retried into success (AT 3), and the judge decides nothing
		// a model could advise on: a person has to look. Files that cannot be put back
		// are the same: another try would work on files nobody can vouch for. So is a
		// container that may still run.
		outcome, err = e.giveUp(step, attempt, result, "")
		return false, outcome, err
	}
	counters := e.counters(step.ID)
	if step.OnFail == runsheet.OnFailRetry && counters.Retries < step.Retries {
		return true, nil, e.countRetry(step, attempt, "on_fail")
	}

	var notes string
	if e.triager != nil && counters.TriageCalls < e.opts.Config.Limits.Triage {
		counters.TriageCalls++
		if err := e.setCounters(step.ID, counters); err != nil {
			return false, nil, err
		}
		decision, err := e.triage(ctx, step, attempt, result)
		if err != nil {
			return false, nil, err
		}
		notes = decision.Notes
		switch {
		case decision.Decision == DecisionRetry && counters.Retries < step.Retries:
			return true, nil, e.countRetry(step, attempt, "triage")
		case decision.Decision == DecisionRetry:
			notes += "\n(triage asked for a retry, but the step has no retries left)"
		case decision.Decision == DecisionFix:
			fixed, fixNotes, err := e.applyFix(ctx, step, decision.FixID)
			if err != nil {
				return false, nil, err
			}
			if fixed {
				return true, nil, e.countRetry(step, attempt, "fix "+decision.FixID)
			}
			notes += "\n" + fixNotes
		}
	}
	outcome, err = e.giveUp(step, attempt, result, notes)
	return false, outcome, err
}

func (e *Engine) countRetry(step runsheet.Step, attempt int, why string) error {
	counters := e.counters(step.ID)
	counters.Retries++
	if err := e.setCounters(step.ID, counters); err != nil {
		return err
	}
	return e.event(rundir.EventRetry, step.ID, attempt, map[string]any{"retry": counters.Retries, "retries": step.Retries, "why": why})
}

// triage asks the Triager. A Triager that fails (model not reachable) is not an internal
// error: the step escalates with the error as note.
func (e *Engine) triage(ctx context.Context, step runsheet.Step, attempt int, result stepResult) (TriageDecision, error) {
	limits := e.opts.Config.Limits
	output, _ := capout.Cap(result.Output, limits.OutputLines, limits.OutputBytes)
	decision, err := e.triager.Triage(ctx, TriageInput{
		Step: step, Attempt: attempt, Command: result.Command, Output: output,
		LastLine: result.LastLine, Failures: result.Failures, Reason: result.Reason,
		RetriesLeft: step.Retries - e.counters(step.ID).Retries, PreviousResult: e.previousResult,
	})
	if ctx.Err() != nil {
		return TriageDecision{}, ctx.Err()
	}
	if err != nil {
		decision = TriageDecision{Decision: DecisionEscalate, Notes: "triage failed: " + err.Error()}
	}
	err = e.event(rundir.EventTriage, step.ID, attempt, map[string]any{
		"decision": decision.Decision, "fix_id": decision.FixID, "notes": decision.Notes,
	})
	return decision, err
}

// applyFix runs the steps of the step's known_fixes entry fixID. They were expanded together
// with the step (Resolve), so they are not expanded again: a `$$` in a fix would turn into a
// variable on the second pass. It reports false, with the reason, if there is no such entry or
// a fix step fails; err is an internal error.
func (e *Engine) applyFix(ctx context.Context, step runsheet.Step, fixID string) (fixed bool, notes string, err error) {
	fixSteps, known := step.KnownFixes[fixID]
	if !known {
		return false, fmt.Sprintf("triage named the unknown fix %q", fixID), nil
	}
	attempt := e.counters(step.ID).TriageCalls
	for i, fixStep := range fixSteps {
		fixStep.ID = fmt.Sprintf("%s-fix-%s-%d", step.ID, fixID, i+1)
		if err := e.event(rundir.EventStepStart, fixStep.ID, attempt, map[string]any{"kind": fixStep.Kind, "fix_of": step.ID}); err != nil {
			return false, "", err
		}
		result, err := e.execute(ctx, fixStep, attempt, nil)
		if err != nil {
			return false, "", err
		}
		if err := e.event(rundir.EventStepEnd, fixStep.ID, attempt, map[string]any{"ok": result.ok(), "reason": result.Reason}); err != nil {
			return false, "", err
		}
		if !result.ok() {
			return false, fmt.Sprintf("fix %s step %d failed: %s: %v", fixID, i+1, result.Reason, result.Failures), nil
		}
	}
	return true, "", nil
}

// giveUp ends the run for a failed step: stopped for on_fail stop (and for a container that may
// still run), else escalated (a judge
// step and a recovery_required failure are always escalated). Either way
// an incident file says why.
func (e *Engine) giveUp(step runsheet.Step, attempt int, result stepResult, notes string) (*Outcome, error) {
	incident, err := e.writeIncident(step, attempt, result, notes)
	if err != nil {
		return nil, err
	}
	outcome := Outcome{Status: rundir.StatusEscalated, Reason: result.Reason, Incident: incident}
	if result.Reason == ReasonSandboxUnconfirmed || (step.OnFail == runsheet.OnFailStop && step.Kind != runsheet.KindJudge && result.Reason != ReasonRecoveryRequired) {
		outcome.Status = rundir.StatusStopped
	} else if err := e.event(rundir.EventEscalation, step.ID, attempt, map[string]any{"reason": result.Reason, "incident": incident}); err != nil {
		return nil, err
	}
	finished, err := e.finish(outcome)
	return &finished, err
}
