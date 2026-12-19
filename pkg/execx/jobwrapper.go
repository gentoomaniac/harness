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

	// exitCodeNoGo is the wrapper's exit code when its go file never appeared: the command was
	// not started and no exit file was written.
	exitCodeNoGo = 125

	// defaultGoTimeout is how long the wrapper waits for its go file.
	defaultGoTimeout = 30 * time.Second

	goPollInterval = 20 * time.Millisecond
)

// jobKillGrace is how long the job may take to end after a forwarded signal before its group
// gets SIGKILL. A variable only so tests can shorten it.
var jobKillGrace = 10 * time.Second

// wrapperArgs are the arguments of the `_job` subcommand.
type wrapperArgs struct {
	exitPath  string
	goPath    string
	goTimeout time.Duration
	argv      []string
}

// parseWrapperArgs reads `--exit-file <path> [--go-file <path>] [--go-timeout <duration>] --
// <command> [args...]`.
func parseWrapperArgs(args []string) (wrapperArgs, error) {
	parsed := wrapperArgs{goTimeout: defaultGoTimeout}
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			parsed.argv = args[i+1:]
			break
		}
		if i+1 == len(args) {
			return parsed, fmt.Errorf("%s needs a value", args[i])
		}
		value := args[i+1]
		switch args[i] {
		case "--exit-file":
			parsed.exitPath = value
		case "--go-file":
			parsed.goPath = value
		case "--go-timeout":
			timeout, err := time.ParseDuration(value)
			if err != nil || timeout <= 0 {
				return parsed, fmt.Errorf("--go-timeout %q is not a positive duration", value)
			}
			parsed.goTimeout = timeout
		default:
			return parsed, fmt.Errorf("unknown argument %q", args[i])
		}
		i++
	}
	if parsed.exitPath == "" || len(parsed.argv) == 0 {
		return parsed, errors.New("--exit-file and a command are required")
	}
	return parsed, nil
}

// RunJobWrapper is the `_job` subcommand: `--exit-file <path> [--go-file <path> [--go-timeout
// <duration>]] -- <argv...>`. With a go file, it first waits for that file to exist (at most the
// timeout, default 30s) and starts nothing before: if the file never appears, or a signal
// arrives first, it ends without starting the command and without an exit file (code 125, or
// 128+signal). That is the launch handshake of design.md §5: the engine releases a job only
// after it recorded the job.
//
// Then it runs argv (no shell, stdin /dev/null, stdout and stderr inherited) as the leader of a
// process group of its own. SIGTERM, SIGINT and SIGHUP are forwarded to that whole group, and
// if the job has not ended jobKillGrace after the first one, the group gets SIGKILL. When the
// job ends, what is left of its group is killed, then its exit code and the end time (Unix
// nanoseconds, on a second line) are written to the exit file atomically. It returns that code: 128+signal for a signalled command, 127 when it could not
// start.
func RunJobWrapper(args []string) int {
	parsed, err := parseWrapperArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\nusage: %s --exit-file <path> [--go-file <path>] [--go-timeout <duration>] -- <command> [args...]\n", jobCommand, err, jobCommand)
		return exitCodeUsage
	}
	argv := parsed.argv

	// Registered before the start, so a signal that arrives early is held and not lost.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(signals)

	if parsed.goPath != "" {
		if code, released := waitForGo(parsed.goPath, parsed.goTimeout, signals); !released {
			return code
		}
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	code := exitCodeNotStarted
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = exitCodeOf(superviseJob(cmd, signals))
	}

	if err := writeFileAtomically(parsed.exitPath, []byte(strconv.Itoa(code)+"\n"+strconv.FormatInt(time.Now().UnixNano(), 10)+"\n")); err != nil {
		fmt.Fprintln(os.Stderr, "write exit file:", err)
	}
	return code
}

// waitForGo waits until goPath exists. When it does not, the returned code is the wrapper's
// exit code.
func waitForGo(goPath string, timeout time.Duration, signals <-chan os.Signal) (code int, released bool) {
	deadline := time.After(timeout)
	tick := time.NewTicker(goPollInterval)
	defer tick.Stop()
	for {
		if _, err := os.Lstat(goPath); err == nil {
			return 0, true
		}
		select {
		case sig := <-signals:
			return exitCodeSignalBase + int(sig.(syscall.Signal)), false
		case <-deadline:
			fmt.Fprintf(os.Stderr, "%s: no go file %s within %s; the command was not started\n", jobCommand, goPath, timeout)
			return exitCodeNoGo, false
		case <-tick.C:
		}
	}
}

// superviseJob forwards signals to the job's group until the job ends, and returns the result
// of cmd.Wait.
func superviseJob(cmd *exec.Cmd, signals <-chan os.Signal) error {
	leader := newGroupLeader(cmd.Process)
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
