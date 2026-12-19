package execx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func shell(script string) []string { return []string{"sh", "-c", script} }

func TestRunExitAndOutput(t *testing.T) {
	tests := []struct {
		name       string
		argv       []string
		wantCode   int
		wantSignal syscall.Signal
		wantOutput string
	}{
		{name: "success", argv: shell("echo hi"), wantOutput: "hi\n"},
		{name: "exit code", argv: shell("echo bad; exit 3"), wantCode: 3, wantOutput: "bad\n"},
		{name: "stdout and stderr in order", argv: shell("echo a; echo b >&2; echo c; echo d >&2"), wantOutput: "a\nb\nc\nd\n"},
		{name: "stdin is /dev/null", argv: shell("cat; echo done"), wantOutput: "done\n"},
		{name: "killed by signal", argv: shell("kill -KILL $$"), wantCode: -1, wantSignal: syscall.SIGKILL},
		{name: "missing binary", argv: []string{"/nonexistent/binary"}, wantCode: 127, wantOutput: "no such file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var log bytes.Buffer
			result, err := Run(context.Background(), Spec{Argv: tt.argv, Log: &log})
			if err != nil {
				t.Fatal(err)
			}
			if result.ExitCode != tt.wantCode || result.Signal != tt.wantSignal {
				t.Errorf("exit = %d signal %v, want %d signal %v", result.ExitCode, result.Signal, tt.wantCode, tt.wantSignal)
			}
			if !strings.Contains(string(result.Output), tt.wantOutput) {
				t.Errorf("output = %q, want it to contain %q", result.Output, tt.wantOutput)
			}
			if log.String() != string(result.Output) {
				t.Errorf("log = %q, output = %q", log.String(), result.Output)
			}
		})
	}
}

func TestRunNotExecutable(t *testing.T) {
	script := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), Spec{Argv: []string{script}})
	if err != nil || result.ExitCode != 127 || !strings.Contains(string(result.Output), "permission denied") {
		t.Errorf("result = %+v, err = %v", result, err)
	}
}

func TestRunDirAndEnv(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), Spec{Argv: shell(`pwd; echo "$HARNESS_TEST_VAR"; echo "$PATH"`), Dir: dir, Env: []string{"HARNESS_TEST_VAR=yes"}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(result.Output), "\n")
	if lines[0] != dir || lines[1] != "yes" || lines[2] != os.Getenv("PATH") {
		t.Errorf("output = %q", result.Output)
	}
}

func TestRunEmptyArgv(t *testing.T) {
	if _, err := Run(context.Background(), Spec{}); err == nil {
		t.Error("want error")
	}
}

func TestRunKeepsTheEndOfLongOutput(t *testing.T) {
	var log countingWriter
	script := `head -c 9000000 /dev/zero | tr '\0' x; echo END`
	result, err := Run(context.Background(), Spec{Argv: shell(script), Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Output) != maxKeptOutput || !result.Truncated {
		t.Errorf("kept %d bytes, truncated = %v", len(result.Output), result.Truncated)
	}
	if !bytes.HasSuffix(result.Output, []byte("xEND\n")) {
		t.Errorf("output does not end with the command's end")
	}
	if log.n != 9000004 {
		t.Errorf("log got %d bytes, want the full 9000004", log.n)
	}
}

func TestRunTailKnowsWhetherItStartsAtALine(t *testing.T) {
	tests := []struct {
		name, script string
		want         bool
	}{
		{"cut at a line boundary", `echo junk; echo id=9; head -c 8388602 /dev/zero | tr '\0' x; echo`, true},
		{"cut inside a line", `head -c 9000000 /dev/zero | tr '\0' x; echo`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := Run(context.Background(), Spec{Argv: shell(tt.script)})
			if err != nil || !result.Truncated || result.TailStartsAtLine != tt.want {
				t.Errorf("truncated = %v, starts at line = %v, want %v (err %v)", result.Truncated, result.TailStartsAtLine, tt.want, err)
			}
		})
	}
}

func TestRunShortOutputIsNotTruncated(t *testing.T) {
	result, err := Run(context.Background(), Spec{Argv: shell("echo hi")})
	if err != nil || result.Truncated {
		t.Errorf("result = %+v, err = %v", result, err)
	}
}

func TestRunTimeoutKillsTheWholeGroup(t *testing.T) {
	killGrace = 300 * time.Millisecond
	t.Cleanup(func() { killGrace = 5 * time.Second })

	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	// Ignored signals are inherited, so both the shell and its sleep survive SIGTERM.
	script := `trap '' TERM; sleep 60 & echo $! > ` + pidFile + `; wait`
	result, err := Run(context.Background(), Spec{Argv: shell(script), Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !result.TimedOut || result.ExitCode != -1 || result.Signal != syscall.SIGKILL {
		t.Errorf("result = %+v, want timed out and killed", result)
	}
	if result.Duration > 3*time.Second {
		t.Errorf("took %v", result.Duration)
	}
	pid := readPID(t, pidFile)
	waitUntil(t, "grandchild gone", func() bool { return processGone(pid) })
}

func TestRunKillsLeftoverGroupMembersWhenCommandEnds(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "background.pid")
	result, err := Run(context.Background(), Spec{Argv: shell(`sleep 60 & echo $! > ` + pidFile + `; echo done`)})
	if err != nil || result.ExitCode != 0 || string(result.Output) != "done\n" || result.Incomplete {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	pid := readPID(t, pidFile)
	waitUntil(t, "background process gone", func() bool { return processGone(pid) })
}

func TestRunReportsOutputHeldOpenOutsideTheGroup(t *testing.T) {
	pipeDrainWait = 200 * time.Millisecond
	t.Cleanup(func() { pipeDrainWait = 2 * time.Second })

	pidFile := filepath.Join(t.TempDir(), "escaped.pid")
	// setsid puts sleep in a session of its own, out of reach of the group kill; the shell waits
	// a moment so that has happened before the group is killed.
	result, err := Run(context.Background(), Spec{Argv: shell(`setsid sleep 1 & echo $! > ` + pidFile + `; sleep 0.2; echo done`)})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Incomplete || result.ExitCode != 0 {
		t.Errorf("result = %+v, want exit 0 and Incomplete", result)
	}
	waitUntil(t, "escaped process gone", func() bool { return processGone(readPID(t, pidFile)) })
}

func TestBuildEnv(t *testing.T) {
	t.Setenv("GIT_EXTERNAL_DIFF", "evil")
	t.Setenv("GIT_PAGER", "less")
	for _, program := range []string{"git", "/usr/bin/git", "./git"} {
		env := buildEnv([]string{program, "status"}, []string{"EXTRA=1"})
		for _, want := range append([]string{"EXTRA=1"}, gitEnv...) {
			if !slices.Contains(env, want) {
				t.Errorf("%s: env lacks %s", program, want)
			}
		}
		for _, entry := range env {
			if strings.HasPrefix(entry, "GIT_EXTERNAL_DIFF=") {
				t.Errorf("%s: env keeps %s", program, entry)
			}
		}
		if got := lastValue(env, "GIT_PAGER"); got != "cat" {
			t.Errorf("%s: GIT_PAGER = %q, want cat", program, got)
		}
	}
	env := buildEnv([]string{"make"}, nil)
	if got := lastValue(env, "GIT_EXTERNAL_DIFF"); got != "evil" {
		t.Errorf("non-git command: GIT_EXTERNAL_DIFF = %q, want it untouched", got)
	}
}

func lastValue(env []string, name string) string {
	value := ""
	for _, entry := range env {
		if v, ok := strings.CutPrefix(entry, name+"="); ok {
			value = v
		}
	}
	return value
}

// readPID waits for a pid file written by a test script and returns the pid in it.
func readPID(t *testing.T, path string) int {
	t.Helper()
	pid := 0
	waitUntil(t, "pid file", func() bool {
		content, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(content)))
		return err == nil
	})
	return pid
}

func TestRunTimeoutLetsTermHandlersEndTheCommand(t *testing.T) {
	result, err := Run(context.Background(), Spec{Argv: shell(`trap 'echo got term; exit 7' TERM; sleep 60 & wait`), Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !result.TimedOut || result.ExitCode != 7 || !strings.Contains(string(result.Output), "got term") {
		t.Errorf("result = %+v, output %q", result, result.Output)
	}
}

func TestRunContextCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	result, err := Run(ctx, Spec{Argv: shell("sleep 60")})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if result.TimedOut || result.ExitCode != -1 || result.Signal != syscall.SIGTERM {
		t.Errorf("result = %+v", result)
	}
}

func TestRunLogErrorDoesNotKillTheCommand(t *testing.T) {
	result, err := Run(context.Background(), Spec{Argv: shell("echo a; echo b"), Log: failingWriter{}})
	if err == nil {
		t.Error("want the log error")
	}
	if result.ExitCode != 0 || string(result.Output) != "a\nb\n" {
		t.Errorf("result = %+v", result)
	}
}

type countingWriter struct{ n int }

func (w *countingWriter) Write(p []byte) (int, error) { w.n += len(p); return len(p), nil }

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// processGone reports whether pid is gone or only a zombie waiting to be reaped.
func processGone(pid int) bool {
	state, _, err := readProcStat(pid)
	return err != nil || state == "Z"
}

func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunReportsIncompleteOutputAlsoWhenTheCommandFails(t *testing.T) {
	pipeDrainWait = 200 * time.Millisecond
	t.Cleanup(func() { pipeDrainWait = 2 * time.Second })

	pidFile := filepath.Join(t.TempDir(), "escaped.pid")
	result, err := Run(context.Background(), Spec{Argv: shell(`setsid sleep 1 & echo $! > ` + pidFile + `; sleep 0.2; echo failing; exit 3`)})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Incomplete || result.ExitCode != 3 {
		t.Errorf("result = %+v, want exit 3 and Incomplete", result)
	}
	waitUntil(t, "escaped process gone", func() bool { return processGone(readPID(t, pidFile)) })
}

func TestRunWithoutWaitidDoesNotKillTheCommand(t *testing.T) {
	waitForLeaderExit = func(int) error { return syscall.EPERM }
	t.Cleanup(func() { waitForLeaderExit = defaultWaitForLeaderExit })

	result, err := Run(context.Background(), Spec{Argv: shell(`sleep 0.2; echo healthy`)})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 0 || string(result.Output) != "healthy\n" || !result.GroupNotCleaned {
		t.Errorf("result = %+v, want exit 0, output and GroupNotCleaned", result)
	}
}

// In degraded mode a timeout still stops the command: the signal goes to the leader alone.
func TestRunWithoutWaitidStillTimesOut(t *testing.T) {
	waitForLeaderExit = func(int) error { return syscall.EPERM }
	t.Cleanup(func() { waitForLeaderExit = defaultWaitForLeaderExit })

	start := time.Now()
	result, err := Run(context.Background(), Spec{Argv: []string{"sleep", "5"}, Timeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !result.TimedOut || !result.GroupNotCleaned || time.Since(start) > 3*time.Second {
		t.Errorf("result = %+v after %v, want a quick timeout with GroupNotCleaned", result, time.Since(start))
	}
}
