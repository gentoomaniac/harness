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
	log, err := os.OpenFile(spec.LogPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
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
	args := append([]string{jobCommand, "--exit-file", spec.ExitPath, "--"}, spec.Argv...)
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
	for name, path := range map[string]string{"log": spec.LogPath, "exit": spec.ExitPath} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("job %s path %q must be absolute", name, path)
		}
	}
	if _, err := os.Lstat(spec.ExitPath); err == nil {
		return fmt.Errorf("job exit file %s already exists; use a fresh path per attempt", spec.ExitPath)
	}
	return nil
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
	if err := syscall.Kill(job.PID, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	state, startTime, err := readProcStat(job.PID)
	return err == nil && state != "Z" && state != "X" && startTime == job.StartTime
}

// ReadExit reads the exit file of a job. ok is false while the file does not exist yet; a file
// that exists but holds no exit code is an error.
func ReadExit(path string) (code int, ok bool, err error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	code, err = strconv.Atoi(strings.TrimSpace(string(content)))
	if err != nil {
		return 0, false, fmt.Errorf("exit file %s: %q is not an exit code", path, content)
	}
	return code, true, nil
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
