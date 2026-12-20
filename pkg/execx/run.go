package execx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	// maxKeptOutput is how much of a command's output Run keeps in memory (the end of it);
	// the full output goes to Spec.Log.
	maxKeptOutput = 8 << 20

	// exitCodeNotStarted is the shell convention for "command not found or not executable".
	exitCodeNotStarted = 127
)

// killGrace is how long a command may take to end after SIGTERM before it gets SIGKILL. A
// variable only so tests can shorten it.
var killGrace = 5 * time.Second

// pipeDrainWait bounds how long Run waits for output after the command itself has ended, in
// case a process that escaped the process group still holds the pipe. A variable only so tests
// can shorten it.
var pipeDrainWait = 2 * time.Second

// Spec describes one command to run.
type Spec struct {
	Argv []string
	// Dir is the working directory; empty means the current one.
	Dir string
	// Env entries ("KEY=value") are added to the environment of this process.
	Env []string
	// Timeout of 0 means none.
	Timeout time.Duration
	// Log, if set, receives the full combined output as it is produced.
	Log io.Writer
}

// Result is what a finished command left behind.
type Result struct {
	// ExitCode is -1 when the command was killed by a signal (see Signal), 127 when it could
	// not be started.
	ExitCode int
	Signal   syscall.Signal
	// Output is stdout and stderr combined, in order: the last 8 MiB at most.
	Output    []byte
	Truncated bool
	// TailStartsAtLine is false when Truncated cut Output in the middle of a line, so its first
	// line is only a piece of one.
	TailStartsAtLine bool
	TimedOut         bool
	// Incomplete means the command ended but its output pipe stayed open past pipeDrainWait
	// (a process outside the command's group holds it), so Output may miss the end.
	Incomplete bool
	// GroupNotCleaned means the exit of the command's leader could not be observed, so what
	// is left of its process group was not killed (see groupLeader).
	GroupNotCleaned bool
	Duration        time.Duration
	// ResourceLimit and IncompleteWhy are set by the sandbox, not by Run: the limit the command
	// hit ("memory", "log_max") and why Output cannot be trusted to be everything.
	ResourceLimit string
	IncompleteWhy string
}

// Run runs spec.Argv without a shell, with stdin on /dev/null and in its own process group.
// On timeout or cancelled ctx the whole group gets SIGTERM, and SIGKILL after five seconds.
// However the command ends, whatever is left of its group is killed, so no descendant
// outlives the step. Descendants that left the group (setsid, daemonizing) are not tracked.
// A command that cannot start is a step failure, not an error: exit code 127 and the reason
// as output. The returned error is for cancellation (ctx.Err()) and for failing to write Log.
func Run(ctx context.Context, spec Spec) (Result, error) {
	if len(spec.Argv) == 0 {
		return Result{}, errors.New("empty command")
	}
	tail := &tailBuffer{max: maxKeptOutput}
	output := &teeWriter{tail: tail, log: spec.Log}

	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = spec.Dir
	cmd.Env = buildEnv(spec.Argv, spec.Env)
	// One pipe for stdout and stderr, so their order is kept. It is made here, not by cmd, to
	// know whether the copier finished even when cmd.Wait reports an exit status first.
	pipeReader, pipeWriter, err := os.Pipe()
	if err != nil {
		return Result{}, fmt.Errorf("create output pipe: %w", err)
	}
	defer pipeReader.Close()
	cmd.Stdout, cmd.Stderr = pipeWriter, pipeWriter
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	started := time.Now()
	result := Result{}
	err = cmd.Start()
	pipeWriter.Close() // the child has its own copy; the reader sees EOF once all copies are gone
	if err != nil {
		fmt.Fprintln(output, err)
		result.ExitCode = exitCodeNotStarted
		return finish(result, tail, started), output.logErr
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(output, pipeReader)
		close(copied)
	}()

	leader := newGroupLeader(cmd.Process)
	ended := make(chan error, 1)
	groupCleaned := false // written before ended is sent, read after it is received
	go func() {
		groupCleaned = leader.killGroupAfterLeaderExit()
		ended <- cmd.Wait()
	}()

	var timeout <-chan time.Time
	if spec.Timeout > 0 {
		timer := time.NewTimer(spec.Timeout)
		defer timer.Stop()
		timeout = timer.C
	}

	var waitErr, runErr error
	select {
	case waitErr = <-ended:
	case <-timeout:
		result.TimedOut = true
		waitErr = terminateGroup(leader, ended)
	case <-ctx.Done():
		runErr = ctx.Err()
		waitErr = terminateGroup(leader, ended)
	}
	fillExit(&result, waitErr)
	result.GroupNotCleaned = !groupCleaned
	result.Incomplete = !drained(pipeReader, copied)
	if runErr == nil {
		runErr = output.logErr
	}
	return finish(result, tail, started), runErr
}

// drained waits up to pipeDrainWait for the copier to reach the end of the output. If it does
// not (a process outside the group holds the pipe), the pipe is closed to stop the copier, so
// nothing writes to the output buffer afterwards, and false is returned.
func drained(pipeReader *os.File, copied <-chan struct{}) bool {
	select {
	case <-copied:
		return true
	case <-time.After(pipeDrainWait):
		pipeReader.Close()
		<-copied
		return false
	}
}

func finish(result Result, tail *tailBuffer, started time.Time) Result {
	result.Output = tail.Bytes()
	result.Truncated = tail.truncated
	result.TailStartsAtLine = !tail.cutMidLine
	result.Duration = time.Since(started)
	return result
}

// terminateGroup stops the command's process group (SIGTERM, then SIGKILL after killGrace) and
// returns the result of cmd.Wait, delivered on ended.
func terminateGroup(leader *groupLeader, ended <-chan error) error {
	leader.signal(syscall.SIGTERM)
	select {
	case err := <-ended:
		return err
	case <-time.After(killGrace):
		leader.signal(syscall.SIGKILL)
		return <-ended
	}
}

// fillExit sets ExitCode and Signal from the error of cmd.Wait.
func fillExit(result *Result, waitErr error) {
	var exitErr *exec.ExitError
	switch {
	case waitErr == nil:
		result.ExitCode = 0
	case errors.As(waitErr, &exitErr):
		status := exitErr.Sys().(syscall.WaitStatus)
		if status.Signaled() {
			result.ExitCode, result.Signal = -1, status.Signal()
		} else {
			result.ExitCode = status.ExitStatus()
		}
	default:
		result.ExitCode = exitCodeNotStarted
	}
}

// teeWriter sends output to the in-memory tail and to the log. A failing log must not kill the
// command (a broken pipe would), so the first log error is kept for Run to report.
type teeWriter struct {
	tail   *tailBuffer
	log    io.Writer
	logErr error
}

func (w *teeWriter) Write(p []byte) (int, error) {
	w.tail.Write(p)
	if w.log != nil && w.logErr == nil {
		_, w.logErr = w.log.Write(p)
	}
	return len(p), nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max       int
	buf       []byte
	truncated bool
	// cutMidLine is true when the last cut fell inside a line: the byte before it is not a newline.
	cutMidLine bool
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	// Trim only when twice as large, so a stream of small writes does not copy every time.
	if len(b.buf) > 2*b.max {
		b.trim()
	}
	return len(p), nil
}

func (b *tailBuffer) trim() {
	b.truncated = true
	b.cutMidLine = b.buf[len(b.buf)-b.max-1] != '\n'
	kept := copy(b.buf, b.buf[len(b.buf)-b.max:])
	b.buf = b.buf[:kept]
}

// Bytes returns the kept tail.
func (b *tailBuffer) Bytes() []byte {
	if len(b.buf) > b.max {
		b.trim()
	}
	return b.buf
}
