package execx

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// startReadyJob starts a long-running job and waits until its wrapper has installed its signal
// handlers: "ready" in the log.
func startReadyJob(t *testing.T) testJob {
	t.Helper()
	job := startTestJob(t, shell("echo ready; exec sleep 60")...)
	waitUntil(t, "job ready", func() bool {
		log, _ := os.ReadFile(job.logPath)
		return strings.Contains(string(log), "ready")
	})
	return job
}

func TestSignalJobSignalsTheStartedProcess(t *testing.T) {
	job := startReadyJob(t)
	signalled, err := SignalJob(*job.Job, syscall.SIGTERM)
	if err != nil || !signalled {
		t.Fatalf("SignalJob = %v, %v", signalled, err)
	}
	waitUntil(t, "exit file", func() bool { _, ok, _ := ReadExit(job.exitPath); return ok })
	if code, _, _ := ReadExit(job.exitPath); code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit code = %d, want the SIGTERM code", code)
	}
}

// A PID that now belongs to another process (a different start time or boot) must get no signal.
func TestSignalJobSkipsAProcessThatIsNotTheStartedOne(t *testing.T) {
	job := startReadyJob(t)
	reused := *job.Job
	reused.StartTime++
	rebooted := *job.Job
	rebooted.BootID = "other-boot"
	for name, candidate := range map[string]Job{"reused pid": reused, "reboot": rebooted} {
		if signalled, err := SignalJob(candidate, syscall.SIGKILL); err != nil || signalled {
			t.Errorf("%s: SignalJob = %v, %v", name, signalled, err)
		}
	}
	if !Alive(*job.Job) {
		t.Error("the process was signalled although its identity did not match")
	}
}

func TestSignalJobOfAGoneProcessIsNotAnError(t *testing.T) {
	if signalled, err := SignalJob(Job{PID: 0x7ffffff0, StartTime: 1}, syscall.SIGTERM); err != nil || signalled {
		t.Errorf("SignalJob = %v, %v", signalled, err)
	}
}

func TestSignalJobWithoutPidfdSendsNothing(t *testing.T) {
	job := startReadyJob(t)
	pidfdOpen = func(int, int) (int, error) { return -1, syscall.ENOSYS }
	t.Cleanup(func() { pidfdOpen = unix.PidfdOpen })

	signalled, err := SignalJob(*job.Job, syscall.SIGKILL)
	if !errors.Is(err, ErrNoPidfd) || signalled {
		t.Errorf("SignalJob = %v, %v; want ErrNoPidfd", signalled, err)
	}
	if !Alive(*job.Job) {
		t.Error("a signal was sent without a pidfd")
	}
}

func TestExitFileHoldsTheEndTime(t *testing.T) {
	before := time.Now()
	job := startTestJob(t, shell("exit 3")...)
	waitUntil(t, "exit file", func() bool { _, ok, _ := ReadExit(job.exitPath); return ok })
	exit, ok, err := ReadExitFile(job.exitPath)
	if err != nil || !ok || exit.Code != 3 {
		t.Fatalf("ReadExitFile = %+v, %v, %v", exit, ok, err)
	}
	if exit.EndedAt.Before(before.Add(-time.Second)) || exit.EndedAt.After(time.Now().Add(time.Second)) {
		t.Errorf("EndedAt = %v, started at about %v", exit.EndedAt, before)
	}
}

func TestStartJobRefusesASymlinkedLog(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	logPath := filepath.Join(dir, "job.log")
	if err := os.Symlink(target, logPath); err != nil {
		t.Fatal(err)
	}
	_, err := StartJob(JobSpec{
		Self: os.Args[0], Argv: shell("echo hi"), Env: []string{wrapperEnv + "=1"},
		LogPath: logPath, ExitPath: filepath.Join(dir, "job.exit"),
	})
	if err == nil {
		t.Error("StartJob followed a symlink at the log path")
	}
	if _, statErr := os.Lstat(target); statErr == nil {
		t.Error("the symlink target was created")
	}
}

func TestReleaseJobRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	goPath := filepath.Join(dir, "job.go")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), goPath); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseJob(goPath); err == nil {
		t.Error("ReleaseJob followed a symlink")
	}
}
