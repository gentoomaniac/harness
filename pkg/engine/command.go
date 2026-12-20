package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/expect"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/sandbox"
)

// checkAllowed splits a command line and applies the policy. The error says why it may not run.
func (e *Engine) checkAllowed(cmdline string) ([]string, error) {
	argv, err := execx.Split(cmdline)
	if err != nil {
		return nil, err
	}
	return argv, e.policy.Check(argv)
}

// runCommandLine runs a command line from the sheet in the working directory, its full output
// going to logPath (none if empty). A refused command is not an error: refusal says why.
// A non-nil box runs it in a container of its own, else it runs on the host.
func (e *Engine) runCommandLine(ctx context.Context, box *stepBox, stepID string, attempt int, cmdline string, timeout time.Duration, logPath string) (result execx.Result, refusal string, err error) {
	argv, err := e.checkAllowed(cmdline)
	if err != nil {
		return execx.Result{}, err.Error(), nil
	}
	result, err = e.runLogged(ctx, box, stepID, attempt, argv, cmdline, timeout, logPath)
	return result, "", err
}

// runLogged runs argv, which the caller has checked against the policy, with the command and
// command_end events around it; cmdline is how the events name the command.
func (e *Engine) runLogged(ctx context.Context, box *stepBox, stepID string, attempt int, argv []string, cmdline string, timeout time.Duration, logPath string) (execx.Result, error) {
	if err := e.event(rundir.EventCommand, stepID, attempt, map[string]any{"command": cmdline, "log": logPath}); err != nil {
		return execx.Result{}, err
	}
	var result execx.Result
	var err error
	if box != nil {
		result, err = e.runInContainer(ctx, box, stepID, attempt, argv, timeout, logPath)
	} else {
		result, err = e.runOnHost(ctx, argv, timeout, logPath)
	}
	if err != nil {
		return result, err
	}
	err = e.event(rundir.EventCommandEnd, stepID, attempt, map[string]any{
		"exit": result.ExitCode, "last_line": lastLine(logPath, result.Output), "duration_ms": result.Duration.Milliseconds(),
		"timed_out": result.TimedOut, "incomplete": result.Incomplete, "group_not_cleaned": result.GroupNotCleaned,
		"resource_limit": result.ResourceLimit,
	})
	return result, err
}

// runOnHost runs argv on the host, its full output going to logPath (none if empty).
func (e *Engine) runOnHost(ctx context.Context, argv []string, timeout time.Duration, logPath string) (execx.Result, error) {
	var log io.Writer
	if logPath != "" {
		file, err := rundir.CreateFile(logPath)
		if err != nil {
			return execx.Result{}, fmt.Errorf("create log: %w", err)
		}
		defer file.Close()
		log = file
	}
	return e.runArgv(ctx, argv, timeout, log, nil)
}

// runArgv runs argv in the working directory without asking the policy: callers did that, or
// are the harness itself (the commit step). env entries ("KEY=value") are added to the
// environment.
func (e *Engine) runArgv(ctx context.Context, argv []string, timeout time.Duration, log io.Writer, env []string) (execx.Result, error) {
	if e.sandboxOn() && e.state != nil && e.state.Sandbox != nil {
		env = append(slices.Clone(env), e.gitPin()...)
	}
	return execx.Run(ctx, execx.Spec{Argv: argv, Dir: e.workDir, Env: env, Timeout: timeout, Log: log})
}

// runCommandStep runs a `command` step: success is `expect` on the real output.
func (e *Engine) runCommandStep(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	logPath, err := e.artifactPath(step.ID, attempt, ".log")
	if err != nil {
		return stepResult{}, err
	}
	box, err := e.boxFor(step)
	if failure := (*stepFailure)(nil); errors.As(err, &failure) {
		return failed(step.Command, failure.reason, failure.detail), nil
	}
	result, err := e.runChecked(ctx, box, step.ID, attempt, step.Command, step.Timeout.Std(), step.Expect, logPath)
	if err != nil || !result.ok() {
		return result, err
	}
	return e.applyCapture(step, result), nil
}

// runChecked runs a command line and applies expect to what it left behind.
// A non-nil box runs the command in a container (see runCommandLine).
func (e *Engine) runChecked(ctx context.Context, box *stepBox, stepID string, attempt int, cmdline string, timeout time.Duration, ex expect.Expect, logPath string) (stepResult, error) {
	run, refusal, err := e.runCommandLine(ctx, box, stepID, attempt, cmdline, timeout, logPath)
	var failure *stepFailure
	if errors.As(err, &failure) {
		return failed(cmdline, failure.reason, failure.detail), nil
	}
	if err != nil {
		return stepResult{}, err
	}
	if refusal != "" {
		return failed(cmdline, ReasonRefused, refusal), nil
	}
	result := stepResult{Command: cmdline, Output: run.Output, FirstLinePartial: !run.TailStartsAtLine, LastLine: lastLine(logPath, run.Output), LogPath: logPath}
	if run.TimedOut {
		result.Reason = ReasonTimeout
		result.Failures = []string{fmt.Sprintf("timed out after %s", timeout)}
		return result, nil
	}
	if run.ResourceLimit != "" {
		result.Reason = ReasonResourceLimit
		result.Failures = []string{resourceLimitMessage(run.ResourceLimit)}
		return result, nil
	}
	got := expect.Result{ExitCode: run.ExitCode, Output: string(run.Output), OutputFile: logPath}
	incompleteWhy := run.IncompleteWhy
	if run.Incomplete {
		incompleteWhy = "output is incomplete: a process outside the command's process group kept the output pipe open"
	}
	return e.checkExpect(stepID, attempt, result, ex, got, incompleteWhy)
}

// resourceLimitMessage says which limit a command hit.
func resourceLimitMessage(limit string) string {
	if limit == sandbox.LimitLogMax {
		return "the command's log grew past [sandbox] log_max and the command was stopped"
	}
	return "the command used more " + limit + " than its limit and was killed"
}

// checkExpect applies ex to the outcome of a command and records the expect event. Output the
// harness could not read to its end (incompleteWhy says why, empty if it could) fails the step:
// the check would run on a guess. File checks go through pathguard (workspace root and deny
// list).
func (e *Engine) checkExpect(stepID string, attempt int, result stepResult, ex expect.Expect, got expect.Result, incompleteWhy string) (stepResult, error) {
	outcome := expect.CheckResolving(ex, got, func(path string) (string, error) {
		return e.guard.ResolveFrom(e.workDir, path)
	})
	failures := outcome.Failures
	if incompleteWhy != "" {
		failures = append(failures, incompleteWhy)
	}
	if len(failures) > 0 {
		result.Reason = ReasonExpectFailed
		result.Failures = failures
	}
	err := e.event(rundir.EventExpect, stepID, attempt, map[string]any{"passed": len(failures) == 0, "failures": failures})
	return result, err
}

// lastLine is the last non-blank line of a command's whole output, read from the end of its log
// when it has one. The in-memory tail could start in the middle of that line. A line over
// expect.MaxLine falls back to the tail: this value is for the incident and the triage input,
// and `expect` fails such an output on its own.
func lastLine(logPath string, tail []byte) string {
	if logPath != "" {
		if line, err := capout.LastLineOfFile(logPath, expect.MaxLine); err == nil {
			return line
		}
	}
	return capout.LastLine(tail)
}

// applyCapture fills result.Captured from the step's capture patterns, matched per line against
// the output (first match, group 1). A pattern without a match fails the step. When the output
// is only a tail cut in the middle of a line, that first piece of a line is not matched.
func (e *Engine) applyCapture(step runsheet.Step, result stepResult) stepResult {
	patterns := step.Regexes().Capture
	if len(patterns) == 0 {
		return result
	}
	output := result.Output
	if result.FirstLinePartial {
		_, output, _ = bytes.Cut(output, []byte("\n"))
	}
	result.Captured = map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(patterns)) {
		match := patterns[name].FindSubmatch(output)
		if match == nil {
			result.Reason = ReasonCaptureFailed
			result.Failures = append(result.Failures, fmt.Sprintf("capture %s: no line matches %s", name, step.Capture[name]))
			continue
		}
		result.Captured[name] = string(match[1])
	}
	if result.Reason != "" {
		result.Captured = nil
	}
	return result
}

// readTail returns the last maxBytes of a file, and whether its first line is only the end of a
// line, cut by the tail.
func readTail(path string, maxBytes int64) (tail []byte, firstLinePartial bool, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	if info.Size() > maxBytes {
		// One byte more than the tail: the one before the cut says whether a line was cut.
		window := make([]byte, maxBytes+1)
		if _, err := file.ReadAt(window, info.Size()-maxBytes-1); err != nil && err != io.EOF {
			return nil, false, err
		}
		return window[1:], window[0] != '\n', nil
	}
	tail, err = io.ReadAll(file)
	return tail, false, err
}
