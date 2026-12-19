package execx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// wrapperEnv makes the test binary act as the harness binary's `_job` command, so jobs can be
// started without building the real one.
const wrapperEnv = "EXECX_TEST_JOB_WRAPPER"

func TestMain(m *testing.M) {
	if os.Getenv(wrapperEnv) != "" {
		jobKillGrace = 300 * time.Millisecond
		os.Exit(RunJobWrapper(os.Args[2:])) // os.Args is [binary, "_job", flags...]
	}
	os.Exit(m.Run())
}

type testJob struct {
	*Job
	logPath, exitPath string
}

// startTestJob starts argv as a job and makes sure nothing of it outlives the test.
func startTestJob(t *testing.T, argv ...string) testJob {
	t.Helper()
	dir := t.TempDir()
	spec := JobSpec{
		Self:     os.Args[0],
		Argv:     argv,
		Env:      []string{wrapperEnv + "=1", "GORACE=atexit_sleep_ms=0"}, // the race detector would delay each exit by 1s
		LogPath:  filepath.Join(dir, "job.log"),
		ExitPath: filepath.Join(dir, "job.exit"),
	}
	job, err := StartJob(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-job.PID, syscall.SIGKILL) // the wrapper leads its own group
		_ = job.Wait()
	})
	return testJob{Job: job, logPath: spec.LogPath, exitPath: spec.ExitPath}
}

func TestJobExitFile(t *testing.T) {
	tests := []struct {
		name string
		argv []string
		want int
	}{
		{name: "success", argv: shell("exit 0"), want: 0},
		{name: "failure", argv: shell("exit 4"), want: 4},
		{name: "signalled", argv: shell("kill -TERM $$"), want: 128 + int(syscall.SIGTERM)},
		{name: "not found", argv: []string{"/nonexistent/binary"}, want: 127},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := startTestJob(t, tt.argv...)
			if err := job.Wait(); err != nil {
				t.Fatal(err)
			}
			code, ok, err := ReadExit(job.exitPath)
			if err != nil || !ok || code != tt.want {
				t.Errorf("ReadExit = %d, %v, %v; want %d", code, ok, err, tt.want)
			}
			entries, err := os.ReadDir(filepath.Dir(job.exitPath))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 2 { // job.log and job.exit, no temp file left
				t.Errorf("folder holds %d entries, want the log and the exit file only", len(entries))
			}
		})
	}
}

func TestJobLogsOutput(t *testing.T) {
	job := startTestJob(t, shell("echo out; echo err >&2; cat; echo after-cat")...)
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(job.logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(log) != "out\nerr\nafter-cat\n" { // cat read /dev/null
		t.Errorf("log = %q", log)
	}
}

func TestJobRunsInItsOwnSession(t *testing.T) {
	job := startTestJob(t, "sleep", "30")
	mySession := sessionOf(t, os.Getpid())
	jobSession := sessionOf(t, job.PID)
	if jobSession != job.PID || jobSession == mySession {
		t.Errorf("job session %d, own session %d, job pid %d: want the job to lead a new session", jobSession, mySession, job.PID)
	}
}

func TestJobAliveWhileRunningAndDeadAfter(t *testing.T) {
	// "ready" in the log means the wrapper has installed its signal handlers and started the job.
	job := startTestJob(t, shell("echo ready; exec sleep 30")...)
	waitUntil(t, "job ready", func() bool {
		log, _ := os.ReadFile(job.logPath)
		return strings.Contains(string(log), "ready")
	})
	if !Alive(*job.Job) {
		t.Fatal("running job: Alive = false")
	}
	if _, ok, _ := ReadExit(job.exitPath); ok {
		t.Error("exit file exists while the job runs")
	}

	// The wrapper forwards the signal to the job, then records how it ended.
	if err := syscall.Kill(job.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "exit file", func() bool { _, ok, _ := ReadExit(job.exitPath); return ok })
	code, _, _ := ReadExit(job.exitPath)
	if code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit code = %d, want 143", code)
	}
	waitUntil(t, "wrapper ended", func() bool { return !Alive(*job.Job) }) // a zombie counts as ended
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	if Alive(*job.Job) {
		t.Error("reaped job: Alive = true")
	}
}

func TestAliveRejectsReusedPID(t *testing.T) {
	job := startTestJob(t, "sleep", "30")
	if !Alive(*job.Job) {
		t.Fatal("running job: Alive = false")
	}
	reused := *job.Job
	reused.StartTime++
	if Alive(reused) {
		t.Error("wrong start time: Alive = true")
	}
	rebooted := *job.Job
	rebooted.BootID = "another-boot"
	if Alive(rebooted) {
		t.Error("wrong boot id: Alive = true")
	}
	if job.BootID == "" {
		t.Error("job has no boot id")
	}
	if Alive(Job{PID: 0x7ffffff0, StartTime: 1}) {
		t.Error("no such process: Alive = true")
	}
}

func TestJobKillsLeftoverGroupMembersWhenItEnds(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "background.pid")
	job := startTestJob(t, shell(`sleep 60 & echo $! > `+pidFile)...)
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "background process gone", func() bool { return processGone(readPID(t, pidFile)) })
}

func TestJobForwardsSignalsToTheWholeGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	job := startTestJob(t, shell(`sleep 60 & echo $! > `+pidFile+`; wait`)...)
	child := readPID(t, pidFile)
	if err := syscall.Kill(job.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "job's child gone", func() bool { return processGone(child) })
	if code, ok, _ := ReadExit(job.exitPath); !ok || code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit = %d, %v", code, ok)
	}
}

// The wrapper here is the test binary in its own process, with jobKillGrace set in TestMain.
func TestJobKillsAGroupThatIgnoresTheSignal(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	job := startTestJob(t, shell(`trap '' TERM; sleep 60 & echo $! > `+pidFile+`; wait`)...)
	child := readPID(t, pidFile)
	if err := syscall.Kill(job.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "job's child gone", func() bool { return processGone(child) })
	if code, ok, _ := ReadExit(job.exitPath); !ok || code != 128+int(syscall.SIGKILL) {
		t.Errorf("exit = %d, %v; want killed", code, ok)
	}
}

func TestJobRestoredFromStateCannotWait(t *testing.T) {
	job := startTestJob(t, "true")
	restored := *job.Job
	restored.cmd = nil
	if err := restored.Wait(); err == nil {
		t.Error("want an error: no waiter")
	}
}

func TestStartJobErrors(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "old.exit")
	if err := os.WriteFile(existing, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		spec JobSpec
	}{
		{name: "empty argv", spec: JobSpec{LogPath: filepath.Join(dir, "l"), ExitPath: filepath.Join(dir, "e")}},
		{name: "relative log path", spec: JobSpec{Argv: []string{"true"}, LogPath: "l", ExitPath: filepath.Join(dir, "e")}},
		{name: "relative exit path", spec: JobSpec{Argv: []string{"true"}, LogPath: filepath.Join(dir, "l"), ExitPath: "e"}},
		{name: "exit file exists", spec: JobSpec{Argv: []string{"true"}, LogPath: filepath.Join(dir, "l"), ExitPath: existing}},
		{name: "log folder missing", spec: JobSpec{Argv: []string{"true"}, LogPath: filepath.Join(dir, "no", "l"), ExitPath: filepath.Join(dir, "e")}},
		{name: "wrapper missing", spec: JobSpec{Self: "/nonexistent/harness", Argv: []string{"true"}, LogPath: filepath.Join(dir, "l"), ExitPath: filepath.Join(dir, "e")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if job, err := StartJob(tt.spec); err == nil {
				t.Errorf("StartJob = %+v, want error", job)
			}
		})
	}
}

func TestReadExit(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tests := []struct {
		name     string
		path     string
		wantCode int
		wantOK   bool
		wantErr  bool
	}{
		{name: "missing", path: filepath.Join(dir, "none")},
		{name: "code and end time", path: write("code", "12\n1700000000000000000\n"), wantCode: 12, wantOK: true},
		{name: "code only", path: write("code-only", "12\n"), wantErr: true},
		{name: "bad end time", path: write("bad-time", "12\nsoon\n"), wantErr: true},
		{name: "garbage", path: write("garbage", "oops"), wantErr: true},
		{name: "empty", path: write("empty", ""), wantErr: true},
		{name: "not a file", path: dir, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, ok, err := ReadExit(tt.path)
			if code != tt.wantCode || ok != tt.wantOK || (err != nil) != tt.wantErr {
				t.Errorf("ReadExit = %d, %v, %v", code, ok, err)
			}
		})
	}
}

func TestRunJobWrapperUsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"--exit-file", "x"}, {"--exit-file", "x", "--"}, {"x", "y", "--", "true"}, {"--exit-file", "x", "true", "false"}} {
		if code := RunJobWrapper(args); code != exitCodeUsage {
			t.Errorf("RunJobWrapper(%q) = %d, want %d", args, code, exitCodeUsage)
		}
	}
}

func TestParseProcStat(t *testing.T) {
	// Fields 4..52 are filled with their own numbers, so field 22 reads 22.
	numbers := make([]string, 0, 49)
	for n := 4; n <= 52; n++ {
		numbers = append(numbers, strconv.Itoa(n))
	}
	rest := " S " + strings.Join(numbers, " ")

	tests := []struct {
		name      string
		stat      string
		wantState string
		wantStart uint64
		wantErr   bool
	}{
		{name: "plain", stat: "1 (sleep)" + rest, wantState: "S", wantStart: 22},
		{name: "spaces and parentheses in comm", stat: "1 (a b) (c) d)" + rest, wantState: "S", wantStart: 22},
		{name: "no parenthesis", stat: "garbage", wantErr: true},
		{name: "too few fields", stat: "1 (x) S 1 2 3", wantErr: true},
		{name: "start time not a number", stat: "1 (x) S " + strings.Repeat("a ", 30), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, start, err := parseProcStat(tt.stat)
			if (err != nil) != tt.wantErr || state != tt.wantState || start != tt.wantStart {
				t.Errorf("parseProcStat = %q, %d, %v", state, start, err)
			}
		})
	}
}

func sessionOf(t *testing.T, pid int) int {
	t.Helper()
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(stat)[strings.LastIndex(string(stat), ")")+1:])
	session, err := strconv.Atoi(fields[3]) // state, ppid, pgrp, session
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestStartJobFailureAfterTheStartStopsTheWholeJob(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "job.pid")
	readStartTime = func(int) (uint64, error) {
		// Wait for the job to run, so the rollback has a process group to stop.
		waitUntil(t, "job started", func() bool { _, err := os.Stat(pidFile); return err == nil })
		return 0, errors.New("injected failure")
	}
	t.Cleanup(func() { readStartTime = defaultReadStartTime })

	job, err := StartJob(JobSpec{
		Self:     os.Args[0],
		Argv:     shell(`echo $$ > ` + pidFile + `; sleep 60`),
		Env:      []string{wrapperEnv + "=1", "GORACE=atexit_sleep_ms=0"},
		LogPath:  filepath.Join(dir, "job.log"),
		ExitPath: filepath.Join(dir, "job.exit"),
	})
	if err == nil {
		t.Fatalf("StartJob = %+v, want an error", job)
	}
	pid := readPID(t, pidFile)
	waitUntil(t, "job gone", func() bool { return processGone(pid) })
}
