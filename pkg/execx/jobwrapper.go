package execx

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

const (
	// exitCodeSignalBase is added to a signal number for the exit code of a signalled command,
	// as shells do.
	exitCodeSignalBase = 128

	// exitCodeUsage is the wrapper's own exit code for bad arguments.
	exitCodeUsage = 2
)

// jobKillGrace is how long the job may take to end after a forwarded signal before its group
// gets SIGKILL. A variable only so tests can shorten it.
var jobKillGrace = 10 * time.Second

// RunJobWrapper is the `_job` subcommand: `--exit-file <path> -- <argv...>`. It runs argv (no
// shell, stdin /dev/null, stdout and stderr inherited) as the leader of a process group of its
// own. SIGTERM, SIGINT and SIGHUP are forwarded to that whole group, and if the job has not
// ended jobKillGrace after the first one, the group gets SIGKILL. When the job ends, what is
// left of its group is killed, then its exit code is written to the exit file atomically. It
// returns that code: 128+signal for a signalled command, 127 when it could not start.
func RunJobWrapper(args []string) int {
	if len(args) < 4 || args[0] != "--exit-file" || args[2] != "--" {
		fmt.Fprintf(os.Stderr, "usage: %s --exit-file <path> -- <command> [args...]\n", jobCommand)
		return exitCodeUsage
	}
	exitPath, argv := args[1], args[3:]

	// Registered before the start, so a signal that arrives early is held and not lost.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(signals)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	code := exitCodeNotStarted
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = exitCodeOf(superviseJob(cmd, signals))
	}

	if err := writeFileAtomically(exitPath, []byte(strconv.Itoa(code)+"\n")); err != nil {
		fmt.Fprintln(os.Stderr, "write exit file:", err)
	}
	return code
}

// superviseJob forwards signals to the job's group until the job ends, and returns the result
// of cmd.Wait.
func superviseJob(cmd *exec.Cmd, signals <-chan os.Signal) error {
	leader := &groupLeader{pid: cmd.Process.Pid}
	ended := make(chan error, 1)
	go func() {
		leader.killGroupAfterLeaderExit()
		ended <- cmd.Wait()
	}()

	var escalate <-chan time.Time
	for {
		select {
		case sig := <-signals:
			leader.signal(sig.(syscall.Signal))
			if escalate == nil {
				escalate = time.After(jobKillGrace)
			}
		case <-escalate:
			leader.signal(syscall.SIGKILL)
		case err := <-ended:
			return err
		}
	}
}

// exitCodeOf maps the error of cmd.Wait to a shell-style exit code.
func exitCodeOf(waitErr error) int {
	var exitErr *exec.ExitError
	switch {
	case waitErr == nil:
		return 0
	case errors.As(waitErr, &exitErr):
		status := exitErr.Sys().(syscall.WaitStatus)
		if status.Signaled() {
			return exitCodeSignalBase + int(status.Signal())
		}
		return status.ExitStatus()
	default:
		return exitCodeNotStarted
	}
}

// writeFileAtomically writes through a temp file in the same folder and renames it, so a
// reader sees either no file or the whole content.
func writeFileAtomically(path string, content []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(content); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}
