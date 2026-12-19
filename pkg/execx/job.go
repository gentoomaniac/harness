package execx

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// bootIDPath holds a random ID that changes with every boot.
const bootIDPath = "/proc/sys/kernel/random/boot_id"

// jobCommand is the hidden subcommand of the harness binary that wraps a detached job.
const jobCommand = "_job"

// JobSpec describes a long command to start detached from this process (design.md §5).
type JobSpec struct {
	// Self is the path of the binary that implements the _job wrapper; empty means this one.
	Self string
	Argv []string
	// Dir is the working directory; empty means the current one.
	Dir string
	// Env entries ("KEY=value") are added to the environment of this process.
	Env []string
	// LogPath is an absolute path; it receives stdout and stderr of the wrapper and the job,
	// appended.
	LogPath string
	// ExitPath is an absolute path where the wrapper writes the job's exit code when it ends.
	// It must not exist yet: use a fresh path for every attempt (`<step>-<attempt>.exit`), so a
	// leftover file can never be mistaken for the result of this job.
	ExitPath string
	// GoPath, if set, is an absolute path the wrapper waits for before it starts the command:
	// the caller records the job first and then releases it with ReleaseJob. A wrapper that
	// never gets the file (the caller crashed in between) ends after GoTimeout without running
	// anything. It must not exist yet. Use a fresh path per attempt, like ExitPath.
	GoPath string
	// GoTimeout is how long the wrapper waits for GoPath; zero means its default of 30s.
	GoTimeout time.Duration
}

// Job identifies a started wrapper process. It is plain data so it can go into state.json;
// StartTime is what tells a live job from a later process that reused the PID.
type Job struct {
	PID int `json:"pid"`
	// StartTime is field 22 of /proc/<pid>/stat: the start in clock ticks since boot.
	StartTime uint64 `json:"start_time"`
	// BootID tells boots apart: start times restart at zero, so after a reboot the same PID and
	// start time could belong to another process.
	BootID    string    `json:"boot_id"`
	StartedAt time.Time `json:"started_at"`

	// cmd is set only for a job started by this process, which can then wait for it.
	cmd *exec.Cmd
}

// rollbackWait bounds how long StartJob waits for the wrapper to end after SIGTERM when it
// takes a started job back: a little more than the wrapper's own jobKillGrace. A variable only
// so tests can shorten it.
var rollbackWait = jobKillGrace + 5*time.Second

// readStartTime reads the start time of a process. A variable only so tests can make it fail.
var readStartTime = defaultReadStartTime

func defaultReadStartTime(pid int) (uint64, error) {
	_, startTime, err := readProcStat(pid)
	return startTime, err
}

// StartJob starts `Self _job --exit-file ExitPath -- Argv...` in a new session with stdin on
// /dev/null, so the job survives this process.
//
// Two attempts could only share one not-yet-existing ExitPath if they ran at the same time;
// they cannot, because the one harness process that starts jobs holds the run lock (design.md
// §5). So checking that ExitPath does not exist is enough.
func StartJob(spec JobSpec) (*Job, error) {
	if len(spec.Argv) == 0 {
		return nil, errors.New("empty job command")
	}
	if err := checkJobPaths(spec); err != nil {
		return nil, err
	}
	self := spec.Self
	if self == "" {
		var err error
		if self, err = os.Executable(); err != nil {
			return nil, fmt.Errorf("find own binary: %w", err)
		}
	}
	// O_NOFOLLOW: the wrapper and the job append to this file through the inherited descriptor,
	// so a symlink swapped in at the path must not redirect that.
	log, err := os.OpenFile(spec.LogPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open job log: %w", err)
	}
	defer log.Close()

	// Everything that can fail is done before the start: afterwards the job would have to be
	// taken back.
	bootID, err := readBootID()
	if err != nil {
		return nil, fmt.Errorf("read boot id: %w", err)
	}
	args := []string{jobCommand, "--exit-file", spec.ExitPath}
	if spec.GoPath != "" {
		args = append(args, "--go-file", spec.GoPath)
		if spec.GoTimeout > 0 {
			args = append(args, "--go-timeout", spec.GoTimeout.String())
		}
	}
	args = append(append(args, "--"), spec.Argv...)
	cmd := exec.Command(self, args...)
	cmd.Dir = spec.Dir
	cmd.Env = buildEnv(spec.Argv, spec.Env)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start job: %w", err)
	}

	startTime, err := readStartTime(cmd.Process.Pid)
	if err != nil {
		stopStartedWrapper(cmd)
		return nil, fmt.Errorf("read start time of job: %w", err)
	}
	return &Job{PID: cmd.Process.Pid, StartTime: startTime, BootID: bootID, StartedAt: started, cmd: cmd}, nil
}

// stopStartedWrapper takes back a wrapper that StartJob started but cannot hand out. SIGTERM
// makes the wrapper stop the job's own process group (a plain kill of the wrapper would leave
// that group running unsupervised); it is waited for, for at most rollbackWait.
func stopStartedWrapper(cmd *exec.Cmd) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(rollbackWait):
		_ = cmd.Process.Kill()
		<-ended
	}
}

func checkJobPaths(spec JobSpec) error {
	paths := map[string]string{"log": spec.LogPath, "exit": spec.ExitPath}
	if spec.GoPath != "" {
		paths["go"] = spec.GoPath
	}
	for name, path := range paths {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("job %s path %q must be absolute", name, path)
		}
	}
	// A leftover go file would release the wrapper at once; a leftover exit file could be
	// taken for this job's result.
	for _, path := range []string{spec.ExitPath, spec.GoPath} {
		if _, err := os.Lstat(path); path != "" && err == nil {
			return fmt.Errorf("job file %s already exists; use a fresh path per attempt", path)
		}
	}
	return nil
}

// ReleaseJob creates the go file of a job started with JobSpec.GoPath, so its wrapper starts
// the command, and makes the file durable: it syncs the file and its directory before it
// returns. It fails if the file exists already. The wrapper may see the file, and run the
// command, before the sync is done; a crash in between can lose the file though the command
// ran, so a caller must record "release under way" durably before it calls ReleaseJob and
// treat that record as "the job may have run".
func ReleaseJob(goPath string) error {
	file, err := os.OpenFile(goPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(goPath))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Wait blocks until the wrapper has ended and reaps it. It only works for a job started by
// this process; a job restored from state has no waiter and is polled with Alive instead. The
// job's outcome is in the exit file, so a non-zero exit is not an error here.
func (j *Job) Wait() error {
	if j.cmd == nil {
		return errors.New("job was not started by this process")
	}
	var exitErr *exec.ExitError
	if err := j.cmd.Wait(); err != nil && !errors.As(err, &exitErr) {
		return err
	}
	return nil
}

// Alive reports whether the wrapper process of job still runs: it exists, is no zombie, and
// still has the start time and boot ID recorded when the job started (otherwise the PID was
// reused, or the machine rebooted).
func Alive(job Job) bool {
	if bootID, err := readBootID(); err != nil || bootID != job.BootID {
		return false
	}
	state, startTime, err := readProcStat(job.PID)
	return err == nil && state != "Z" && state != "X" && startTime == job.StartTime
}

// ErrNoPidfd means the kernel offers no pidfd (before Linux 5.3). Without one a signal to a
// recorded PID could hit an unrelated process that reused it, so SignalJob sends nothing.
var ErrNoPidfd = errors.New("pidfd_open is not supported: a recorded process cannot be signalled safely, so the harness sends no signal (needs Linux 5.3 or later)")

// pidfdOpen is a variable only so tests can make the kernel lack pidfd.
var pidfdOpen = unix.PidfdOpen

// SignalJob sends sig to the wrapper process of job, if that process is still the one that was
// started, and reports whether it did. The order matters: a pidfd is opened first, it stays
// bound to the process it was opened for, and only then is the identity (boot ID, start time,
// not a zombie) checked. A PID that was reused before the open fails that check; one reused
// after it cannot be reached through the pidfd. So the signal never goes to another process. A
// process that is gone is not an error. Without pidfd support the result is ErrNoPidfd.
func SignalJob(job Job, sig syscall.Signal) (signalled bool, err error) {
	fd, err := pidfdOpen(job.PID, 0)
	switch {
	case errors.Is(err, syscall.ESRCH):
		return false, nil
	case errors.Is(err, syscall.ENOSYS), errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EINVAL):
		return false, fmt.Errorf("%w: %v", ErrNoPidfd, err)
	case err != nil:
		return false, err
	}
	defer unix.Close(fd)
	if !Alive(job) {
		return false, nil
	}
	if err := unix.PidfdSendSignal(fd, sig, nil, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Exit is what the wrapper writes to the exit file when the job ends.
type Exit struct {
	Code int
	// EndedAt is the wall-clock time the job ended, as the wrapper saw it. A wall-clock time, so
	// it can be compared after a restart of the harness (a monotonic reading would not survive
	// one).
	EndedAt time.Time
}

// ReadExit reads the exit code from the exit file of a job; see ReadExitFile.
func ReadExit(path string) (code int, ok bool, err error) {
	exit, ok, err := ReadExitFile(path)
	return exit.Code, ok, err
}

// ReadExitFile reads the exit file of a job: the exit code on the first line and, on the second,
// the end time in Unix nanoseconds. ok is false while the file does not exist yet; a file that
// exists but holds no exit code and end time is an error.
func ReadExitFile(path string) (exit Exit, ok bool, err error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Exit{}, false, nil
	}
	if err != nil {
		return Exit{}, false, err
	}
	fields := strings.Fields(string(content))
	if len(fields) != 2 {
		return Exit{}, false, fmt.Errorf("exit file %s: %q is not an exit code and an end time", path, content)
	}
	if exit.Code, err = strconv.Atoi(fields[0]); err != nil {
		return Exit{}, false, fmt.Errorf("exit file %s: %q is not an exit code", path, fields[0])
	}
	nanos, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return Exit{}, false, fmt.Errorf("exit file %s: %q is not an end time", path, fields[1])
	}
	exit.EndedAt = time.Unix(0, nanos)
	return exit, true, nil
}

func readBootID() (string, error) {
	content, err := os.ReadFile(bootIDPath)
	return strings.TrimSpace(string(content)), err
}

// readProcStat returns the process state letter and start time from /proc/<pid>/stat.
func readProcStat(pid int) (state string, startTime uint64, err error) {
	content, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", 0, err
	}
	return parseProcStat(string(content))
}

// Field numbers of /proc/<pid>/stat (proc(5)); the fields after the command name start at 3.
const (
	statStateField     = 3
	statStartTimeField = 22
)

// parseProcStat reads the state (field 3) and start time (field 22). The command name in
// field 2 is in parentheses and may contain spaces and parentheses itself, so the fields are
// counted after the last ")".
func parseProcStat(stat string) (state string, startTime uint64, err error) {
	end := strings.LastIndex(stat, ")")
	if end < 0 {
		return "", 0, fmt.Errorf("unexpected /proc stat format: %q", stat)
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) <= statStartTimeField-statStateField {
		return "", 0, fmt.Errorf("unexpected /proc stat format: %q", stat)
	}
	startTime, err = strconv.ParseUint(fields[statStartTimeField-statStateField], 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("unexpected /proc stat start time: %w", err)
	}
	return fields[0], startTime, nil
}
