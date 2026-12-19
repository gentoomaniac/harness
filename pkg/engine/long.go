package engine

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/gentoomaniac/local-harness/pkg/capout"
	"github.com/gentoomaniac/local-harness/pkg/execx"
	"github.com/gentoomaniac/local-harness/pkg/expect"
	"github.com/gentoomaniac/local-harness/pkg/rundir"
	"github.com/gentoomaniac/local-harness/pkg/runsheet"
)

// maxJobOutput is how much of a job's log the engine keeps in memory for `last_line`, `capture`
// and incidents (the end). `expect` reads the whole file.
const maxJobOutput = 8 << 20

// exitCodeNotStarted is the exit code execx.Run gives a command that could not be started.
const exitCodeNotStarted = 127

// minSettleStep keeps the status polling in the settle window from spinning.
const minSettleStep = 10 * time.Millisecond

// verdict is what one status output says about the job (design.md §5, fresh results).
type verdict string

const (
	verdictPending verdict = "pending"
	verdictDone    verdict = "done"
	verdictFailed  verdict = "failed"
)

// judgeStatus applies the `done` and `fail` patterns to a status output and reads its id (the
// first group of `status_id` on the last line, "" if there is none). With `fresh`, only a
// status whose id differs from the baseline counts (fresh reports whether it does); one with
// the baseline's id or no id is the state before this job started, so it is pending. The
// baseline itself is read with an empty baselineID, and its verdict is not used: the patterns
// are never applied to the pre-start status.
func judgeStatus(step runsheet.Step, output []byte, baselineID string) (v verdict, id string, fresh bool) {
	regexes := step.Regexes()
	last := capout.LastLine(output)
	if regexes.StatusID != nil {
		if match := regexes.StatusID.FindStringSubmatch(last); match != nil {
			id = match[1]
		}
	}
	fresh = id != "" && id != baselineID
	if step.Fresh && !fresh {
		return verdictPending, id, false
	}
	for _, pattern := range regexes.Fail {
		if pattern.Match(output) {
			return verdictFailed, id, fresh
		}
	}
	if regexes.Done.MatchString(last) {
		return verdictDone, id, fresh
	}
	return verdictPending, id, fresh
}

// statusReading is one run of the status command.
type statusReading struct {
	Output []byte
	// Unreliable is why the output cannot be trusted ("" if it can): the command was refused, did
	// not start, timed out, or its output was cut or not read to the end. A non-zero exit code
	// is no reason by itself: a status script may exit non-zero for a stale or failed run, and
	// the patterns read the text. Exit code 127 is the exception: it is what a command that
	// could not be started (or found) gives, and its text says nothing about the job.
	Unreliable string
	// CutByBound is set when the command was stopped by the bound `until` (the end of the step's
	// deadline or of the settle window) rather than by its own timeout.
	CutByBound bool
}

// statusOutput runs the step's status command once. It may run until `until` at most (and
// never longer than runsheet.DefaultTimeout): a status poll must not outlive the step's
// deadline or the settle window.
func (e *Engine) statusOutput(ctx context.Context, step runsheet.Step, until time.Time) (statusReading, error) {
	argv, err := e.checkAllowed(step.Status)
	if err != nil {
		return statusReading{Unreliable: fmt.Sprintf("the status command %q is refused: %v", step.Status, err)}, nil
	}
	// A timeout of zero would mean no limit, so a deadline that has passed still gives a little.
	timeout := min(runsheet.DefaultTimeout, max(until.Sub(e.clock.Now()), time.Millisecond))
	result, err := e.runArgv(ctx, argv, timeout, nil, nil)
	if err != nil {
		return statusReading{}, err
	}
	reading := statusReading{Output: result.Output}
	switch {
	case result.TimedOut:
		reading.Unreliable = fmt.Sprintf("the status command timed out after %s", timeout)
		reading.CutByBound = timeout < runsheet.DefaultTimeout
	case result.ExitCode == exitCodeNotStarted && result.Signal == 0:
		reading.Unreliable = "the status command could not be started (exit code 127): " + capout.LastLine(result.Output)
	case result.Truncated:
		reading.Unreliable = "the status output is longer than the harness keeps and was cut"
	case result.Incomplete:
		reading.Unreliable = "the status output is incomplete: a process outside the command's process group kept the output pipe open"
	}
	return reading, nil
}

// runLongCommandStep starts the job (or, after a resume, re-attaches to it) and waits for it.
// The model is never called while waiting.
func (e *Engine) runLongCommandStep(ctx context.Context, step runsheet.Step, attempt int, job *rundir.JobState) (stepResult, error) {
	var waiter *execx.Job
	if job == nil {
		var refused stepResult
		var err error
		if job, waiter, refused, err = e.startJob(ctx, step, attempt); job == nil {
			return refused, err
		}
	}
	return e.awaitJob(ctx, step, attempt, job, waiter)
}

// startJob takes the baseline status and starts the job with the launch handshake (design.md
// §5): record the launch in the state (launching), start the wrapper, record its PID (started),
// record that the release is under way (releasing), create the go file durably, and record that
// the job runs (running). The wrapper runs nothing before the go file exists, so a crash before
// `releasing` can never leave a job running that the state does not know; from `releasing` on
// the job may have run, and a resume never starts another one. When it returns no job, the
// result says why the step failed (or err is an internal error).
func (e *Engine) startJob(ctx context.Context, step runsheet.Step, attempt int) (*rundir.JobState, *execx.Job, stepResult, error) {
	for _, cmdline := range []string{step.Status, step.Command} {
		if _, err := e.checkAllowed(cmdline); err != nil {
			return nil, nil, failed(cmdline, ReasonRefused, fmt.Sprintf("%q: %v", cmdline, err)), nil
		}
	}
	argv, _ := execx.Split(step.Command)

	// An empty baseline is only right for a status that was read reliably and has no id yet;
	// a status that could not be read would let any old result pass as fresh.
	baseline := ""
	if step.Fresh {
		reading, err := e.statusOutput(ctx, step, e.clock.Now().Add(runsheet.DefaultTimeout))
		if err != nil {
			return nil, nil, stepResult{}, err
		}
		if reading.Unreliable != "" {
			return nil, nil, failed(step.Status, ReasonStatusUnreliable, "before the start: "+reading.Unreliable), nil
		}
		_, baseline, _ = judgeStatus(step, reading.Output, "")
	}

	logPath, err := e.artifactPath(step.ID, attempt, ".log")
	if err != nil {
		return nil, nil, stepResult{}, err
	}
	exitPath, err := e.artifactPath(step.ID, attempt, ".exit")
	if err != nil {
		return nil, nil, stepResult{}, err
	}
	goPath, err := e.artifactPath(step.ID, attempt, ".exit.go")
	if err != nil {
		return nil, nil, stepResult{}, err
	}

	// (a) Say that a launch is under way. A crash after this has no PID to find: the attempt is
	// abandoned on resume, and its wrapper, if it exists, never gets its go file.
	job := &rundir.JobState{
		Phase: rundir.JobLaunching, StepID: step.ID, Attempt: attempt,
		LogPath: logPath, ExitPath: exitPath, GoPath: goPath, BaselineID: baseline,
	}
	e.state.Job = job
	e.state.Status = rundir.StatusWaitingJob
	if err := e.save(); err != nil {
		return nil, nil, stepResult{}, err
	}
	if err := e.event(rundir.EventJobLaunch, step.ID, attempt, map[string]any{"command": step.Command, "log": logPath, "exit_file": exitPath, "go_file": goPath}); err != nil {
		return nil, nil, stepResult{}, err
	}
	if err := e.afterLaunchStage("launching"); err != nil {
		return nil, nil, stepResult{}, err
	}

	// (b) Start the wrapper. It waits for the go file.
	started, err := execx.StartJob(execx.JobSpec{
		Self: e.opts.Self, Argv: argv, Dir: e.workDir, Env: e.opts.JobEnv,
		LogPath: logPath, ExitPath: exitPath, GoPath: goPath, GoTimeout: e.jobGoTimeout,
	})
	if err != nil {
		return nil, nil, stepResult{}, err
	}
	if err := e.afterLaunchStage("started"); err != nil {
		return nil, nil, stepResult{}, err
	}

	// (c) Record who it is. If this fails, the wrapper ends on its own when the go file does not come.
	job.Job = *started
	job.Phase = rundir.JobStarted
	if err := e.save(); err != nil {
		return nil, nil, stepResult{}, err
	}
	if err := e.event(rundir.EventJobStart, step.ID, attempt, map[string]any{
		"command": step.Command, "pid": job.PID, "log": logPath, "exit_file": exitPath, "baseline_id": baseline,
	}); err != nil {
		return nil, nil, stepResult{}, err
	}
	if err := e.afterLaunchStage("recorded"); err != nil {
		return nil, nil, stepResult{}, err
	}

	// (d) Say that the release is under way, durably, before the go file can exist: once it does,
	// the job may run at any moment, even if the file is later lost in a crash.
	job.Phase = rundir.JobReleasing
	if err := e.save(); err != nil {
		return nil, nil, stepResult{}, err
	}
	if err := e.afterLaunchStage("releasing"); err != nil {
		return nil, nil, stepResult{}, err
	}

	// (e) Release it: the go file and its folder are synced before ReleaseJob returns.
	if err := execx.ReleaseJob(goPath); err != nil {
		return nil, nil, stepResult{}, fmt.Errorf("release job: %w", err)
	}
	if err := e.afterLaunchStage("released"); err != nil {
		return nil, nil, stepResult{}, err
	}
	job.Phase = rundir.JobRunning
	if err := e.save(); err != nil {
		return nil, nil, stepResult{}, err
	}
	if err := e.afterLaunchStage("running"); err != nil {
		return nil, nil, stepResult{}, err
	}
	return job, started, stepResult{}, nil
}

func (e *Engine) afterLaunchStage(stage string) error {
	if e.hooks.afterLaunchStage == nil {
		return nil
	}
	return e.hooks.afterLaunchStage(stage)
}

// reconcileJob decides what a resume does with the job the state records. A job in `launching`
// or `started` never got its go file, so its command never ran: it is abandoned, and the step
// starts a new attempt with new file names. If its wrapper was recorded and still lives (it
// waits for a go file that is not coming), it is killed first. A job in `releasing` or `running`
// may have run: it is never abandoned, because starting a second one could duplicate the job.
// The caller re-attaches to it, and judges it from its exit file if the wrapper is gone.
func (e *Engine) reconcileJob(job *rundir.JobState) (*rundir.JobState, error) {
	if job == nil || job.GoPath == "" {
		return job, nil
	}
	if job.Phase != rundir.JobLaunching && job.Phase != rundir.JobStarted {
		return job, nil
	}
	if _, err := os.Lstat(job.GoPath); err == nil {
		return job, nil // the state is behind: the go file exists, so the job may have run
	}
	killed := false
	if job.Phase == rundir.JobStarted {
		var err error
		if killed, err = execx.SignalJob(job.Job, syscall.SIGKILL); err != nil {
			return nil, fmt.Errorf("stop the wrapper of the abandoned launch: %w", err)
		}
	}
	if err := e.event(rundir.EventJobAbandoned, job.StepID, job.Attempt, map[string]any{"phase": job.Phase, "pid": job.PID, "killed": killed}); err != nil {
		return nil, err
	}
	e.state.Job = nil
	e.state.Status = rundir.StatusRunning
	return nil, e.save()
}

// jobWait is the state of waiting for one job.
type jobWait struct {
	engine  *Engine
	step    runsheet.Step
	attempt int
	job     *rundir.JobState
	// deadline is when the job must have ended: its start plus the step's timeout.
	deadline time.Time
	// sawFresh is set once a status with a new id was seen.
	sawFresh bool
	lastLine string
	// unreliable is why the status could not be trusted at the last poll that counts ("" if it
	// could). A poll cut short by the end of the settle window does not count once an earlier
	// poll was reliable: running out of time says nothing about the status.
	unreliable   string
	readReliably bool
}

// poll runs the status command, for at most until, and records what it says. An unreliable
// status says nothing: the verdict stays pending and the job keeps being waited for.
func (w *jobWait) poll(ctx context.Context, until time.Time) (verdict, error) {
	reading, err := w.engine.statusOutput(ctx, w.step, until)
	if err != nil {
		return verdictPending, err
	}
	if !(reading.CutByBound && w.readReliably) {
		w.unreliable = reading.Unreliable
	}
	if reading.Unreliable != "" {
		err := w.engine.event(rundir.EventJobStatus, w.step.ID, w.attempt, map[string]any{"unreliable": reading.Unreliable, "verdict": verdictPending})
		return verdictPending, err
	}
	w.readReliably = true
	v, id, fresh := judgeStatus(w.step, reading.Output, w.job.BaselineID)
	w.sawFresh = w.sawFresh || fresh
	w.lastLine = capout.LastLine(reading.Output)
	err = w.engine.event(rundir.EventJobStatus, w.step.ID, w.attempt, map[string]any{"last_line": w.lastLine, "id": id, "verdict": v})
	return v, err
}

// awaitJob waits until the job ends, polling the status every `poll`, then settles the result.
//
// A job that is already over when the run resumes (its wrapper is gone) is settled first,
// before any timeout is armed: it is judged by the end time in its exit file, so a job that
// ended in time but was resumed late passes or fails on its merits, not on the clock of the
// resume.
func (e *Engine) awaitJob(ctx context.Context, step runsheet.Step, attempt int, job *rundir.JobState, waiter *execx.Job) (stepResult, error) {
	w := &jobWait{engine: e, step: step, attempt: attempt, job: job, deadline: job.StartedAt.Add(step.Timeout.Std())}
	// An abort decided before a crash still stands after the resume.
	if job.Abort != "" {
		return e.abortJob(ctx, w, e.watchEnd(ctx, job.Job, waiter), job.Abort, job.AbortDetail)
	}
	if waiter == nil && !execx.Alive(job.Job) {
		return e.settleJob(ctx, w)
	}
	ended := e.watchEnd(ctx, job.Job, waiter)
	timeout := e.clock.After(w.deadline.Sub(e.clock.Now()))
	pollTick := e.clock.After(step.Poll.Std())
	for {
		select {
		case <-ctx.Done():
			return stepResult{}, ctx.Err()
		case <-ended:
			return e.settleJob(ctx, w)
		case <-timeout:
			return e.timeoutOrSettle(ctx, w, ended)
		case <-pollTick:
			v, err := w.poll(ctx, w.deadline)
			if err != nil {
				return stepResult{}, err
			}
			if v == verdictFailed {
				return e.abortJob(ctx, w, ended, ReasonJobFailed, "a fail pattern matched the status: "+w.lastLine)
			}
			// The poll may have run into the deadline: that is a timeout like any other, with the
			// verdict saved before anything is signalled.
			if !e.clock.Now().Before(w.deadline) {
				return e.timeoutOrSettle(ctx, w, ended)
			}
			pollTick = e.clock.After(step.Poll.Std())
		}
	}
}

// timeoutOrSettle handles the deadline: a job whose exit file is there already and says it ended
// before the deadline is settled on its merits (the timer and the end of the job raced); any
// other job is stopped as timed out.
func (e *Engine) timeoutOrSettle(ctx context.Context, w *jobWait, ended <-chan struct{}) (stepResult, error) {
	if exit, found, err := execx.ReadExitFile(w.job.ExitPath); err == nil && found && !exit.EndedAt.After(w.deadline) {
		return e.settleJob(ctx, w)
	}
	return e.abortJob(ctx, w, ended, ReasonTimeout, fmt.Sprintf("job did not end within %s", w.step.Timeout.Std()))
}

// watchEnd returns a channel that closes when the job's wrapper has ended: waited for when this
// process started it, else polled with Alive (a resumed run has no waiter).
func (e *Engine) watchEnd(ctx context.Context, job execx.Job, waiter *execx.Job) <-chan struct{} {
	ended := make(chan struct{})
	if waiter != nil {
		go func() {
			_ = waiter.Wait()
			close(ended)
		}()
		return ended
	}
	go func() {
		for execx.Alive(job) {
			select {
			case <-ctx.Done():
				return
			case <-e.clock.After(e.aliveInterval):
			}
		}
		close(ended)
	}()
	return ended
}

// abortJob stops a job the engine has decided failed (fail pattern, timeout) and returns the
// failure. The verdict is saved before anything is signalled, and it wins over what the job does
// next: a crash after the save, a job that still exits 0 or a status that then says done cannot
// turn the failure into a success on resume. The one exception is a timeout: it is provisional,
// and an exit file that says the job ended before the deadline overrules it (see below).
//
// The wrapper gets SIGTERM, which it forwards to the job's process group; the wrapper itself
// sends SIGKILL to that group 10 s later (execx.RunJobWrapper). If the wrapper has not ended
// when the grace period (Options.JobKillGrace) is over, it gets SIGKILL too. That ends the
// wrapper but not necessarily the job: a wrapper that ignores both signals is the one case where
// a stopped job's processes may live on, and the log says what happened. Signals go through a
// pidfd (execx.SignalJob); without pidfd support nothing is signalled and the step fails with an
// internal error.
func (e *Engine) abortJob(ctx context.Context, w *jobWait, ended <-chan struct{}, reason, detail string) (stepResult, error) {
	if w.job.Abort == "" {
		w.job.Abort, w.job.AbortDetail = reason, detail
		if err := e.save(); err != nil {
			return stepResult{}, err
		}
		if e.hooks.beforeAbortSignal != nil {
			if err := e.hooks.beforeAbortSignal(); err != nil {
				return stepResult{}, err
			}
		}
	}
	if _, err := execx.SignalJob(w.job.Job, syscall.SIGTERM); err != nil {
		return stepResult{}, fmt.Errorf("stop job: %w", err)
	}
	select {
	case <-ended:
	case <-e.clock.After(e.jobKillGrace):
		if _, err := execx.SignalJob(w.job.Job, syscall.SIGKILL); err != nil {
			return stepResult{}, fmt.Errorf("kill job: %w", err)
		}
		select {
		case <-ended:
		case <-ctx.Done():
			return stepResult{}, ctx.Err()
		}
	case <-ctx.Done():
		return stepResult{}, ctx.Err()
	}
	// A timeout is provisional: the job may have ended in time and only its exit file came late.
	if reason == ReasonTimeout {
		if exit, found, err := execx.ReadExitFile(w.job.ExitPath); err == nil && found && !exit.EndedAt.After(w.deadline) {
			err := e.event(rundir.EventTimeoutOverruled, w.step.ID, w.attempt, map[string]any{"ended_at": exit.EndedAt, "deadline": w.deadline})
			if err != nil {
				return stepResult{}, err
			}
			return e.settleJob(ctx, w)
		}
	}
	if err := e.event(rundir.EventJobEnd, w.step.ID, w.attempt, map[string]any{"reason": reason, "stopped": true}); err != nil {
		return stepResult{}, err
	}
	return e.jobResult(w, reason, detail)
}

// jobResult is a failed result with the end of the job's log as output.
func (e *Engine) jobResult(w *jobWait, reason string, failures ...string) (stepResult, error) {
	output, firstLinePartial, err := readTail(w.job.LogPath, maxJobOutput)
	if err != nil {
		return stepResult{}, err
	}
	return stepResult{
		Reason: reason, Failures: failures, Command: w.step.Command, Output: output, FirstLinePartial: firstLinePartial,
		LastLine: lastLine(w.job.LogPath, output), LogPath: w.job.LogPath,
	}, nil
}

// settleJob decides the result of a job that has ended: its exit file must exist and say it was
// written before the deadline, the status must say done (it may lag, so it is polled for up to
// `settle`), and `expect` must hold for the job's own log and exit code.
func (e *Engine) settleJob(ctx context.Context, w *jobWait) (stepResult, error) {
	step := w.step
	exit, found, err := execx.ReadExitFile(w.job.ExitPath)
	if err != nil || !found {
		detail := "the job ended without writing its exit file (it was killed)"
		if err != nil {
			detail = err.Error()
		}
		if err := e.event(rundir.EventJobEnd, step.ID, w.attempt, map[string]any{"reason": ReasonKilled}); err != nil {
			return stepResult{}, err
		}
		return e.jobResult(w, ReasonKilled, detail)
	}
	if err := e.event(rundir.EventJobEnd, step.ID, w.attempt, map[string]any{"exit": exit.Code, "ended_at": exit.EndedAt}); err != nil {
		return stepResult{}, err
	}
	if exit.EndedAt.After(w.deadline) {
		return e.jobResult(w, ReasonTimeout, fmt.Sprintf("job ended at %s, after the deadline %s (start plus timeout %s)",
			exit.EndedAt.Format(time.RFC3339), w.deadline.Format(time.RFC3339), step.Timeout.Std()))
	}

	settleEnd := e.clock.Now().Add(step.Settle.Std())
	settleStep := min(step.Poll.Std(), max(step.Settle.Std()/5, minSettleStep))
	for {
		v, err := w.poll(ctx, settleEnd)
		if err != nil {
			return stepResult{}, err
		}
		if v == verdictFailed {
			return e.jobResult(w, ReasonJobFailed, "a fail pattern matched the status: "+w.lastLine)
		}
		if v == verdictDone {
			break
		}
		if !e.clock.Now().Before(settleEnd) {
			return e.notDone(w)
		}
		select {
		case <-ctx.Done():
			return stepResult{}, ctx.Err()
		case <-e.clock.After(settleStep):
		}
	}

	result, err := e.jobResult(w, "")
	if err != nil {
		return stepResult{}, err
	}
	got := expect.Result{ExitCode: exit.Code, Output: string(result.Output), OutputFile: w.job.LogPath}
	if result, err = e.checkExpect(step.ID, w.attempt, result, step.Expect, got, false); err != nil || !result.ok() {
		return result, err
	}
	return e.applyCapture(step, result), nil
}

// notDone is the failure of a job that ended, and whose status never said done in the settle
// window: a status that could not be read is its own failure, and one that never got a new id
// is the stale-result trap (design.md §5, rule 4).
func (e *Engine) notDone(w *jobWait) (stepResult, error) {
	if w.unreliable != "" {
		return e.jobResult(w, ReasonStatusUnreliable, "the job ended, and in the settle window the status could not be read: "+w.unreliable)
	}
	if w.step.Fresh && !w.sawFresh {
		return e.jobResult(w, ReasonStale, fmt.Sprintf(
			"the job ended but the status id stayed %q (last status line: %s); the runner may reuse ids, then `fresh` cannot be used with it",
			w.job.BaselineID, w.lastLine))
	}
	return e.jobResult(w, ReasonJobFailed, "the job ended but the status never reached done; last status line: "+w.lastLine)
}
