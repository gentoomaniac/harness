package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

const (
	// detachLogPattern names the file in the run folder that gets the output of a detached
	// launch; n counts the launches of the run (a follow-up that died before it wrote its state
	// is launched again, and each launch keeps its own log).
	detachLogPattern = "harness-%d.log"
	// detachStartTimeout is how long a detaching `run` waits for its background process to
	// write the run's state.json before it calls the start failed.
	detachStartTimeout = 10 * time.Second
	// resumeSettle is how long a detaching `resume` waits for its child to fail before it
	// takes the child for started.
	resumeSettle = time.Second
)

// detach starts the run in a new session as a second `harness run` of this binary that uses
// the run folder made here, and returns the path of its log once the child has saved
// state.json, so that a `status` right after sees the run. See startBackground.
func (e Env) detach(run *rundir.Run, configPath string, args RunArgs) (string, error) {
	configPath, err := filepath.Abs(configPath)
	if err != nil {
		return "", err
	}
	sheetPath, err := filepath.Abs(args.Sheet)
	if err != nil {
		return "", err
	}
	childArgs := []string{"run", sheetPath, "--config", configPath, "--run-id", run.ID}
	if e.Workspace != "" {
		childArgs = append(childArgs, "--workspace", e.Workspace)
	}
	if args.Model != "" {
		childArgs = append(childArgs, "--model", args.Model)
	}
	if args.Parent != "" {
		childArgs = append(childArgs, "--parent", args.Parent)
	}
	for _, pair := range args.Vars {
		childArgs = append(childArgs, "--var", pair)
	}
	for _, pair := range args.CallerVars {
		childArgs = append(childArgs, "--caller-var", pair)
	}
	return e.startBackground(run, childArgs, run.HasState)
}

// detachResume is detach for `harness resume`. The refusals are the parent's to give: the caller
// has checked that the run is not finished and not changed (resumeEngine), and here that no
// process drives it. The run has a state already, so there is no sign that the child took over;
// the caller learns that from `status`. The child is given resumeSettle to crash: one that ends
// sooner with a run result (exit code 0, 2, 3 or 4) is a quick resume, any other end is
// "exited early" with its log (it can be a refusal that came up in between, too).
func (e Env) detachResume(run *rundir.Run, configPath string, args ResumeArgs) (string, error) {
	if run.Locked() {
		return "", fmt.Errorf("run %s is driven by another process (`status` shows it); resume it when that process has ended", run.ID)
	}
	configPath, err := filepath.Abs(configPath)
	if err != nil {
		return "", err
	}
	childArgs := []string{"resume", run.ID, "--config", configPath}
	if e.Workspace != "" {
		childArgs = append(childArgs, "--workspace", e.Workspace)
	}
	if args.Model != "" {
		childArgs = append(childArgs, "--model", args.Model)
	}
	settled := time.Now().Add(resumeSettle)
	return e.startBackground(run, childArgs, func() bool { return time.Now().After(settled) })
}

// startBackground starts this binary with childArgs in a new session, its stdout and stderr in
// <run>/harness-<n>.log, and returns the log's path once ready says the child has taken over;
// if the child dies first, it reports what the log says. The child is the one that takes the
// run lock and drives the run, as in a foreground run; Ctrl-C in the terminal does not reach
// it (own session).
func (e Env) startBackground(run *rundir.Run, childArgs []string, ready func() bool) (string, error) {
	self := e.Executable
	if self == "" {
		var err error
		if self, err = os.Executable(); err != nil {
			return "", fmt.Errorf("find own binary: %w", err)
		}
	}
	log, err := createDetachLog(run)
	if err != nil {
		return "", err
	}
	defer log.Close()
	logPath := log.Name()
	child := exec.Command(self, childArgs...)
	child.Stdout, child.Stderr = log, log
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return "", fmt.Errorf("start the background run: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	deadline := time.After(detachStartTimeout)
	for !ready() {
		select {
		case err := <-exited:
			if ready() || ranToResult(err) {
				return logPath, nil // it started and ended in the time it took to look: a quick run, not a failed start
			}
			output, _ := os.ReadFile(logPath)
			return "", fmt.Errorf("the background process exited early (%v), see %s; its output:\n%s", err, logPath, output)
		case <-deadline:
			return "", fmt.Errorf("the background run did not start within %s; see %s", detachStartTimeout, logPath)
		case <-time.After(20 * time.Millisecond):
		}
	}
	return logPath, nil
}

// ranToResult is whether a child's end is the end of a run (exit code 0, 2, 3 or 4, design.md
// §13) and not a refusal or a failure to start (1).
func ranToResult(waitErr error) bool {
	var exitErr *exec.ExitError
	if waitErr == nil {
		return true
	}
	return errors.As(waitErr, &exitErr) && exitErr.ExitCode() > 1
}

// createDetachLog makes the log file of this launch: the first harness-<n>.log that does not
// exist. Files are created exclusively and never reused, so a launch cannot write into a file
// that something else put there, and a relaunch of the same run is not refused for its log.
func createDetachLog(run *rundir.Run) (*os.File, error) {
	for n := 1; ; n++ {
		path := run.Path(fmt.Sprintf(detachLogPattern, n))
		log, err := rundir.CreateFile(path)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("create %s: %w", path, err)
		}
		return log, nil
	}
}
