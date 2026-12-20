package sandbox_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/sandbox"
	"github.com/gentoomaniac/harness/pkg/sandbox/sandboxtest"
)

// liveAttempt is a real attempt: a container of the test image running script with 64 MiB of
// memory, 50 processes and one CPU, logging to a k8s-file log.
type liveAttempt struct {
	t     *testing.T
	life  sandbox.Lifecycle
	spec  sandbox.Spec
	saved []sandbox.Attempt
}

func newLiveAttempt(t *testing.T, name, script string) *liveAttempt {
	t.Helper()
	image, imageID := sandboxtest.Require(t)
	log := filepath.Join(t.TempDir(), "out.log")
	a := &liveAttempt{t: t}
	a.life = sandbox.Lifecycle{
		Client: sandbox.NewClient(),
		Save: func(saved sandbox.Attempt) error {
			if saved.ID != "" && (len(a.saved) == 0 || a.saved[len(a.saved)-1].ID == "") {
				sandboxtest.RemoveOnCleanup(t, saved.ID)
			}
			a.saved = append(a.saved, saved)
			return nil
		},
		LogPoll: 50 * time.Millisecond,
	}
	a.spec = sandbox.Spec{
		Attempt: sandbox.Attempt{StepID: "s", Attempt: 1, Owner: "test" + name, Name: "harness-test-" + name, Image: imageID, LogPath: log},
		CreateArgs: []string{
			"--pull", "never", "--name", "harness-test-" + name, "--label", sandboxtest.TestLabel, "--label", "harness.owner=test" + name,
			"--init", "--network", "none", "--memory", "64m", "--pids-limit", "50", "--cpus", "1", "--tmpfs", "/tmp:size=512m",
			"--log-driver", "k8s-file", "--log-opt", "path=" + log, image, "sh", "-c", script,
		},
		Limits: sandbox.Limits{MemoryBytes: 64 << 20, Pids: 50, CPUs: 1},
	}
	return a
}

func (a *liveAttempt) run() (sandbox.Result, time.Duration) {
	a.t.Helper()
	started := time.Now()
	result, err := a.life.Run(context.Background(), a.spec)
	if err != nil {
		a.t.Fatalf("Run: %v", err)
	}
	return result, time.Since(started)
}

func TestLiveInfo(t *testing.T) {
	_, imageID := sandboxtest.Require(t)
	client := sandbox.NewClient()
	info, err := client.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Version == "" || !info.Rootless || info.CgroupVersion != "v2" || !slices.Contains(info.Controllers, "memory") {
		t.Errorf("info = %+v", info)
	}
	if id, err := client.ImageID(context.Background(), imageID); err != nil || id != imageID {
		t.Errorf("ImageID(%q) = %q, %v", imageID, id, err)
	}
}

func TestLiveAttemptExitCodeAndLog(t *testing.T) {
	a := newLiveAttempt(t, "exit", "echo out; echo err >&2; exit 7")
	result, took := a.run()
	t.Logf("create, limits, run and remove took %s", took)
	if result.Outcome.ExitCode != 7 || result.Outcome.OOMKilled || !result.Removed {
		t.Errorf("result = %+v", result)
	}
	raw, err := os.ReadFile(a.spec.Attempt.LogPath)
	if err != nil || !strings.Contains(string(raw), " stdout F out\n") || !strings.Contains(string(raw), " stderr F err\n") {
		t.Errorf("log = %q, %v", raw, err)
	}
	if info, _ := os.Stat(a.spec.Attempt.LogPath); info.Mode().Perm() != 0o600 {
		t.Errorf("log mode = %v, want 0600", info.Mode())
	}
	if _, err := a.life.Client.Inspect(context.Background(), a.saved[len(a.saved)-1].ID); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("the container is still there: %v", err)
	}
}

func TestLiveAttemptMemoryLimitIsOOMKilled(t *testing.T) {
	a := newLiveAttempt(t, "oom", "head -c 200000000 /dev/zero > /tmp/big; echo survived")
	result, took := a.run()
	t.Logf("the OOM kill took %s", took)
	if !result.Outcome.OOMKilled {
		t.Errorf("result = %+v, want OOMKilled", result)
	}
}

func TestLiveAttemptTimeoutKillsEverythingIncludingSetsid(t *testing.T) {
	a := newLiveAttempt(t, "timeout", "setsid sleep 300 & sleep 300")
	a.spec.Timeout = time.Second
	result, took := a.run()
	t.Logf("the timeout stop took %s", took)
	if !result.TimedOut || !result.Removed {
		t.Errorf("result = %+v", result)
	}
	if out, _ := exec.Command("pgrep", "-fx", "sleep 300").Output(); len(out) > 0 {
		t.Errorf("a process of the container outlived it: %s", out)
	}
	if abort := a.saved[len(a.saved)-1].Abort; abort != "timeout" {
		t.Errorf("abort = %q", abort)
	}
}

func TestLiveAttemptRefusesAnUnappliedLimit(t *testing.T) {
	a := newLiveAttempt(t, "limit", "echo should not run")
	a.spec.Limits.Pids = 51 // the container was created with 50
	_, err := a.life.Run(context.Background(), a.spec)
	if !errors.Is(err, sandbox.ErrUnavailable) || !strings.Contains(err.Error(), "pids.max") {
		t.Errorf("err = %v, want ErrUnavailable about pids.max", err)
	}
	if raw, _ := os.ReadFile(a.spec.Attempt.LogPath); strings.Contains(string(raw), "should not run") {
		t.Error("the command ran although a limit did not hold")
	}
}

func TestLiveCrashAfterCreateIsCleanedUpByID(t *testing.T) {
	a := newLiveAttempt(t, "crash", "echo should not run")
	crash := errors.New("crash")
	a.life.Hook = func(phase sandbox.Phase) error {
		if phase == sandbox.PhaseStarted {
			return crash
		}
		return nil
	}
	if _, err := a.life.Run(context.Background(), a.spec); !errors.Is(err, crash) {
		t.Fatal(err)
	}
	recorded := a.saved[len(a.saved)-1]
	if recorded.Phase != sandbox.PhaseStarted || recorded.ID == "" {
		t.Fatalf("recorded = %+v", recorded)
	}
	note, err := a.life.Abandon(context.Background(), recorded)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("abandon: %s", note)
	if _, err := a.life.Client.Inspect(context.Background(), recorded.ID); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("the container survived Abandon: %v", err)
	}
}

func TestLiveAbandonLeavesAForeignContainerWithTheSameNameAlone(t *testing.T) {
	image, _ := sandboxtest.Require(t)
	client := sandbox.NewClient()
	ctx := context.Background()
	foreign, err := client.Create(ctx, []string{
		"--pull", "never", "--name", "harness-test-foreign", "--label", sandboxtest.TestLabel, "--label", "harness.owner=someone-else", image, "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	sandboxtest.RemoveOnCleanup(t, foreign)

	_, err = sandbox.Lifecycle{Client: client}.Abandon(ctx, sandbox.Attempt{Phase: sandbox.PhaseLaunching, Owner: "test-owner", Name: "harness-test-foreign"})
	if err == nil || !strings.Contains(err.Error(), "left alone") {
		t.Errorf("Abandon = %v, want a refusal", err)
	}
	if found, err := client.Inspect(ctx, foreign); err != nil || found.Status != "created" {
		t.Errorf("the foreign container: %+v, %v", found, err)
	}
}
