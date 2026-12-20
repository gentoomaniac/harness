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
)

// detach starts the run in a new session as a second `harness run` of this binary that uses
// the run folder made here, with stdout and stderr in <run>/harness-<n>.log. The parent prints the
// run id and returns once the child has saved state.json, so that a `status` right after sees
// the run; if the child dies first, the parent reports what the log says. The child is the one
// that takes the run lock and drives the run, as in a foreground run; Ctrl-C in the terminal
// does not reach it (own session).
func (e Env) detach(run *rundir.Run, configPath string, args RunArgs) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, fmt.Errorf("find own binary: %w", err)
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return 0, err
	}
	sheetPath, err := filepath.Abs(args.Sheet)
	if err != nil {
		return 0, err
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

	log, err := createDetachLog(run)
	if err != nil {
		return 0, err
	}
	defer log.Close()
	logPath := log.Name()
	child := exec.Command(self, childArgs...)
	child.Stdout, child.Stderr = log, log
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return 0, fmt.Errorf("start the background run: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	deadline := time.After(detachStartTimeout)
	for !run.HasState() {
		select {
		case err := <-exited:
			if run.HasState() {
				break // it started and ended in the time it took to look: a quick run, not a failed start
			}
			output, _ := os.ReadFile(logPath)
			return 0, fmt.Errorf("the background run ended before it started (%v); its output:\n%s", err, output)
		case <-deadline:
			return 0, fmt.Errorf("the background run did not start within %s; see %s", detachStartTimeout, logPath)
		case <-time.After(20 * time.Millisecond):
		}
	}
	fmt.Fprintf(e.Stdout, "run %s\nfolder %s\nlog %s\nfollow it with: harness tail -f %s\n", run.ID, run.Dir, logPath, run.ID)
	return 0, nil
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
