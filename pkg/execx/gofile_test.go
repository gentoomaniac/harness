package execx

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startGatedJob starts a job that waits for its go file. The command writes "ran" to a marker
// file, so a test can tell whether the command was ever started.
func startGatedJob(t *testing.T, goTimeout time.Duration) (job testJob, goPath, marker string) {
	t.Helper()
	dir := t.TempDir()
	marker = filepath.Join(dir, "marker")
	goPath = filepath.Join(dir, "job.exit.go")
	spec := JobSpec{
		Self:      os.Args[0],
		Argv:      shell("echo ran > " + marker),
		Env:       []string{wrapperEnv + "=1", "GORACE=atexit_sleep_ms=0"},
		LogPath:   filepath.Join(dir, "job.log"),
		ExitPath:  filepath.Join(dir, "job.exit"),
		GoPath:    goPath,
		GoTimeout: goTimeout,
	}
	started, err := StartJob(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-started.PID, syscall.SIGKILL)
		_ = started.Wait()
	})
	return testJob{Job: started, logPath: spec.LogPath, exitPath: spec.ExitPath}, goPath, marker
}

func TestWrapperRunsNothingBeforeTheGoFile(t *testing.T) {
	job, goPath, marker := startGatedJob(t, 10*time.Second)
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command ran before the go file existed")
	}
	if err := ReleaseJob(goPath); err != nil {
		t.Fatal(err)
	}
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	if code, ok, err := ReadExit(job.exitPath); err != nil || !ok || code != 0 {
		t.Errorf("ReadExit = %d, %v, %v", code, ok, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the command did not run after the go file: %v", err)
	}
}

func TestWrapperWithoutGoFileEndsWithoutRunningAndWithoutExitFile(t *testing.T) {
	job, _, marker := startGatedJob(t, 200*time.Millisecond)
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran without a go file")
	}
	if _, ok, _ := ReadExit(job.exitPath); ok {
		t.Error("an exit file was written although the command never ran")
	}
	if log, _ := os.ReadFile(job.logPath); !strings.Contains(string(log), "no go file") {
		t.Errorf("log = %q", log)
	}
}

func TestWrapperSignalledWhileWaitingForTheGoFileDoesNotRun(t *testing.T) {
	job, goPath, marker := startGatedJob(t, 10*time.Second)
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(job.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	// Even a go file that appears later must not start anything: the wrapper is gone.
	_ = ReleaseJob(goPath)
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran after the wrapper was signalled")
	}
}

func TestStartJobRefusesAnExistingGoFile(t *testing.T) {
	dir := t.TempDir()
	goPath := filepath.Join(dir, "job.exit.go")
	if err := ReleaseJob(goPath); err != nil {
		t.Fatal(err)
	}
	_, err := StartJob(JobSpec{
		Self: os.Args[0], Argv: []string{"true"}, LogPath: filepath.Join(dir, "log"),
		ExitPath: filepath.Join(dir, "job.exit"), GoPath: goPath,
	})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("StartJob error = %v", err)
	}
	if err := ReleaseJob(goPath); err == nil {
		t.Error("ReleaseJob over an existing file succeeded")
	}
}

func TestWrapperGoFlagUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--exit-file", "x", "--go-file"},
		{"--exit-file", "x", "--go-timeout", "soon", "--", "true"},
		{"--exit-file", "x", "--go-timeout", "0s", "--", "true"},
		{"--exit-file", "x", "--bogus", "1", "--", "true"},
	} {
		if code := RunJobWrapper(args); code != exitCodeUsage {
			t.Errorf("RunJobWrapper(%q) = %d, want %d", args, code, exitCodeUsage)
		}
	}
}
