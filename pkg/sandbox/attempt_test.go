package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeContainer is a one-container podman: it keeps a status, answers the calls Lifecycle makes
// and lets `podman wait` block until the test (or `stop`) ends the container.
type fakeContainer struct {
	fakeRunner
	status    string // "" before create; created, initialized, running, exited
	labels    map[string]string
	exitCode  int
	oom       bool
	createErr string
	startErr  string
	// startErrRan makes a failing `podman start` leave a running container, as one that
	// started the process and then failed (a timeout, a cancelled call) would.
	startErrRan bool
	startedAt   time.Time     // when `podman start` ran
	runFor      time.Duration // how long after its start the command is reported to have ended
	ended       chan struct{}
	endOnce     sync.Once
	mu          sync.Mutex
}

func newFakeContainer() *fakeContainer {
	f := &fakeContainer{ended: make(chan struct{}), labels: map[string]string{}}
	f.answer = f.handle
	return f
}

func (f *fakeContainer) end() {
	f.endOnce.Do(func() {
		f.mu.Lock()
		f.status = "exited"
		f.mu.Unlock()
		close(f.ended)
	})
}

func (f *fakeContainer) handle(args []string) (Output, error) {
	if args[0] == "wait" {
		<-f.ended
		return Output{Stdout: []byte(fmt.Sprintln(f.exitCode))}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case args[0] == "create":
		if f.createErr != "" {
			return Output{ExitCode: 125, Stderr: []byte(f.createErr)}, nil
		}
		f.status = "created"
		return Output{Stdout: []byte(testID + "\n")}, nil
	case args[0] == "init":
		f.status = "initialized"
	case args[0] == "start":
		if f.startErr != "" {
			if f.startErrRan {
				f.status, f.startedAt = "running", time.Now()
			}
			return Output{ExitCode: 125, Stderr: []byte(f.startErr)}, nil
		}
		f.status = "running"
		f.startedAt = time.Now()
	case args[0] == "stop":
		if f.runFor == 0 {
			f.runFor = time.Since(f.startedAt)
		}
		f.mu.Unlock()
		f.end()
		f.mu.Lock()
	case args[0] == "rm":
		f.status = ""
	case args[0] == "container" && args[1] == "inspect":
		if f.status == "" {
			return Output{ExitCode: 125, Stderr: []byte("Error: no such container")}, nil
		}
		started, finished := "0001-01-01T00:00:00Z", "0001-01-01T00:00:00Z"
		if f.status == "running" || f.status == "exited" {
			started = f.startedAt.UTC().Format(time.RFC3339Nano)
		}
		if f.status == "exited" {
			finished = f.startedAt.Add(f.runFor).UTC().Format(time.RFC3339Nano)
		}
		info := map[string]any{
			"Id": testID, "Name": "harness-owner-step-1", "Image": "img",
			"State":  map[string]any{"Status": f.status, "Pid": 4242, "ExitCode": f.exitCode, "OOMKilled": f.oom, "StartedAt": started, "FinishedAt": finished},
			"Config": map[string]any{"Labels": f.labels},
		}
		out, _ := json.Marshal([]any{info})
		return Output{Stdout: out}, nil
	}
	return Output{}, nil
}

// fakeCgroups makes the /proc and /sys/fs/cgroup trees of a container with these limits.
func fakeCgroups(t *testing.T, memory, pids, cpu string) (procRoot, cgroupRoot string) {
	t.Helper()
	procRoot, cgroupRoot = t.TempDir(), t.TempDir()
	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(procRoot, "4242", "cgroup"), "0::/user.slice/libpod-x.scope/container\n")
	dir := filepath.Join(cgroupRoot, "user.slice", "libpod-x.scope", "container")
	write(filepath.Join(dir, "memory.max"), memory+"\n")
	write(filepath.Join(dir, "pids.max"), pids+"\n")
	write(filepath.Join(dir, "cpu.max"), cpu+"\n")
	return procRoot, cgroupRoot
}

type harness struct {
	t      *testing.T
	pod    *fakeContainer
	life   Lifecycle
	spec   Spec
	saved  []Attempt
	logDir string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, pod: newFakeContainer(), logDir: t.TempDir()}
	procRoot, cgroupRoot := fakeCgroups(t, "67108864", "50", "100000 100000")
	h.life = Lifecycle{
		Client: Client{Runner: h.pod}, ProcRoot: procRoot, CgroupRoot: cgroupRoot, LogPoll: 10 * time.Millisecond,
		Save: func(a Attempt) error { h.saved = append(h.saved, a); return nil },
	}
	logPath := filepath.Join(h.logDir, "step-1.log")
	if err := os.WriteFile(logPath, []byte("raw\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	h.spec = Spec{
		Attempt:    Attempt{StepID: "step", Attempt: 1, Owner: "owner", Name: "harness-owner-step-1", Image: "img", LogPath: logPath},
		CreateArgs: []string{"--name", "harness-owner-step-1", "img", "true"},
		Limits:     Limits{MemoryBytes: 64 << 20, Pids: 50, CPUs: 1},
	}
	return h
}

func (h *harness) phases() []Phase {
	var phases []Phase
	for _, a := range h.saved {
		if len(phases) == 0 || phases[len(phases)-1] != a.Phase {
			phases = append(phases, a.Phase)
		}
	}
	return phases
}

func TestRunHappyPath(t *testing.T) {
	h := newHarness(t)
	h.pod.exitCode = 3
	go func() { time.Sleep(30 * time.Millisecond); h.pod.end() }()

	result, err := h.life.Run(context.Background(), h.spec)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome.ExitCode != 3 || result.TimedOut || result.LimitReason != "" || !result.Removed {
		t.Errorf("result = %+v", result)
	}
	wantPhases := []Phase{PhaseLaunching, PhaseStarted, PhaseReleasing, PhaseRunning, PhaseEnded}
	if !slices.Equal(h.phases(), wantPhases) {
		t.Errorf("phases = %v, want %v", h.phases(), wantPhases)
	}
	if got := h.saved[1].ID; got != testID {
		t.Errorf("the id saved with phase started = %q", got)
	}
	if last := h.saved[len(h.saved)-1]; last.Outcome == nil || last.Outcome.ExitCode != 3 {
		t.Errorf("the outcome was not saved before the container was removed: %+v", last)
	}
	wantVerbs := []string{"create", "init", "inspect", "start", "wait", "inspect", "rm"}
	if got := h.pod.verbs(); !slices.Equal(got, wantVerbs) {
		t.Errorf("podman calls = %v, want %v", got, wantVerbs)
	}
	info, err := os.Stat(h.spec.Attempt.LogPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("log mode = %v, %v; want 0600", info.Mode(), err)
	}
}

func TestRunReportsOOM(t *testing.T) {
	h := newHarness(t)
	h.pod.exitCode, h.pod.oom = 137, true
	go func() { time.Sleep(20 * time.Millisecond); h.pod.end() }()
	result, err := h.life.Run(context.Background(), h.spec)
	if err != nil || !result.Outcome.OOMKilled || result.Outcome.ExitCode != 137 {
		t.Errorf("result = %+v, %v", result, err)
	}
}

func TestRunRefusesAUnappliedLimit(t *testing.T) {
	tests := []struct {
		name, memory, pids, cpu string
	}{
		{"memory", "max", "50", "100000 100000"},
		{"pids", "67108864", "max", "100000 100000"},
		{"cpu", "67108864", "50", "max 100000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.life.ProcRoot, h.life.CgroupRoot = fakeCgroups(t, tt.memory, tt.pids, tt.cpu)
			result, err := h.life.Run(context.Background(), h.spec)
			if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), tt.name) {
				t.Errorf("err = %v, want ErrUnavailable naming %s", err, tt.name)
			}
			if h.pod.called("start") || !h.pod.called("rm") || !result.Removed {
				t.Errorf("start was called or the container was not removed:\n%s", h.pod)
			}
		})
	}
}

func TestRunMemoryRoundedToPages(t *testing.T) {
	h := newHarness(t)
	h.life.ProcRoot, h.life.CgroupRoot = fakeCgroups(t, "67104768", "50", "100000 100000") // 64 MiB - 1 page + 1... still within one page
	go func() { time.Sleep(20 * time.Millisecond); h.pod.end() }()
	h.spec.Limits.MemoryBytes = 67108864 - 100
	if _, err := h.life.Run(context.Background(), h.spec); err != nil {
		t.Errorf("a limit rounded down to a page was refused: %v", err)
	}
}

func TestRunCreateAndStartFailuresAreUnavailable(t *testing.T) {
	h := newHarness(t)
	h.pod.createErr = "Error: image not known"
	if _, err := h.life.Run(context.Background(), h.spec); !errors.Is(err, ErrUnavailable) {
		t.Errorf("create failure: %v", err)
	}

	h = newHarness(t)
	h.pod.startErr = "Error: crun: boom"
	result, err := h.life.Run(context.Background(), h.spec)
	if !errors.Is(err, ErrUnavailable) || !result.Removed || !h.pod.called("rm") {
		t.Errorf("start failure: %v, %+v", err, result)
	}
}

func TestRunTimeoutSavesTheIntentBeforeStopping(t *testing.T) {
	h := newHarness(t)
	h.spec.Timeout = 30 * time.Millisecond
	sawIntent := false
	h.pod.answer = func(args []string) (Output, error) {
		if args[0] == "stop" {
			last := h.saved[len(h.saved)-1]
			sawIntent = last.Abort == AbortTimeout && strings.Contains(last.AbortDetail, "timed out")
		}
		return h.pod.handle(args)
	}
	result, err := h.life.Run(context.Background(), h.spec)
	if err != nil || !result.TimedOut || !h.pod.called("stop") || !result.Removed {
		t.Fatalf("result = %+v, %v\n%s", result, err, h.pod)
	}
	if !sawIntent {
		t.Error("stop ran before the abort intent was saved")
	}
	if got := h.pod.calls[slices.IndexFunc(h.pod.calls, func(c []string) bool { return c[0] == "stop" })]; strings.Join(got, " ") != "stop --time 10 "+testID {
		t.Errorf("stop call = %v", got)
	}
}

func TestRunStopsAnAttemptWhoseLogPassesLogMax(t *testing.T) {
	h := newHarness(t)
	h.spec.LogMax = 10
	if err := os.WriteFile(h.spec.Attempt.LogPath, []byte(strings.Repeat("x", 100)), 0o640); err != nil {
		t.Fatal(err)
	}
	result, err := h.life.Run(context.Background(), h.spec)
	if err != nil || result.LimitReason != LimitLogMax || !h.pod.called("stop") {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if abort := h.saved[len(h.saved)-1].Abort; abort != "resource_limit" {
		t.Errorf("abort = %q", abort)
	}
}

func TestRunCancelledStopsAndRemoves(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	result, err := h.life.Run(ctx, h.spec)
	if !errors.Is(err, context.Canceled) || !result.Removed || !h.pod.called("stop") {
		t.Errorf("result = %+v, %v\n%s", result, err, h.pod)
	}
}

func TestRunCrashAtEveryPhaseLeavesTheContainerAlone(t *testing.T) {
	for _, crashAt := range []Phase{PhaseLaunching, PhaseStarted, PhaseReleasing, PhaseRunning, PhaseEnded} {
		t.Run(string(crashAt), func(t *testing.T) {
			h := newHarness(t)
			crash := errors.New("crash")
			h.life.Hook = func(phase Phase) error {
				if phase == crashAt {
					return crash
				}
				return nil
			}
			go func() { time.Sleep(30 * time.Millisecond); h.pod.end() }()
			result, err := h.life.Run(context.Background(), h.spec)
			if !errors.Is(err, crash) || result.Removed {
				t.Errorf("result = %+v, %v", result, err)
			}
			if h.pod.called("rm") {
				t.Errorf("a crash ran cleanup:\n%s", h.pod)
			}
			h.pod.end()
			if last := h.saved[len(h.saved)-1]; last.Phase != crashAt {
				t.Errorf("the last saved phase is %s, want %s", last.Phase, crashAt)
			}
		})
	}
}

func TestAbandon(t *testing.T) {
	attempt := Attempt{StepID: "step", Attempt: 1, Owner: "owner", Name: "harness-owner-step-1"}
	tests := []struct {
		name       string
		phase      Phase
		id         string
		status     string
		labels     map[string]string
		wantErr    string
		wantVerbs  []string
		wantRemove bool
	}{
		{"launching, nothing created", PhaseLaunching, "", "", nil, "", []string{"inspect"}, false},
		{"launching, ours and never started", PhaseLaunching, "", "created", map[string]string{"harness.owner": "owner"}, "", []string{"inspect", "inspect", "rm"}, true},
		{"launching, same name, other owner", PhaseLaunching, "", "created", map[string]string{"harness.owner": "someone"}, "left alone", []string{"inspect"}, false},
		{"launching, ours but it ran", PhaseLaunching, "", "running", map[string]string{"harness.owner": "owner"}, "left alone", []string{"inspect"}, false},
		{"started, created", PhaseStarted, testID, "created", nil, "", []string{"inspect", "rm"}, true},
		{"started, gone", PhaseStarted, testID, "", nil, "", []string{"inspect"}, false},
		{"running", PhaseRunning, testID, "running", nil, "", []string{"inspect", "stop", "rm"}, true},
		{"ended", PhaseEnded, testID, "exited", nil, "", []string{"inspect", "rm"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := newFakeContainer()
			pod.status, pod.labels = tt.status, tt.labels
			a := attempt
			a.Phase, a.ID = tt.phase, tt.id
			note, err := Lifecycle{Client: Client{Runner: pod}}.Abandon(context.Background(), a)
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Abandon = %q, %v; want error %q", note, err, tt.wantErr)
			}
			if got := pod.verbs(); !slices.Equal(got, tt.wantVerbs) {
				t.Errorf("podman calls = %v, want %v", got, tt.wantVerbs)
			}
			if tt.wantRemove {
				for _, call := range pod.calls {
					if (call[0] == "rm" || call[0] == "stop") && call[len(call)-1] != testID {
						t.Errorf("%v does not act on the full id", call)
					}
				}
			}
		})
	}
}

func TestRunFailedStartOfARunningContainerSavesTheOutcomeBeforeRemoving(t *testing.T) {
	h := newHarness(t)
	h.pod.startErr, h.pod.startErrRan = "Error: timed out", true
	result, err := h.life.Run(context.Background(), h.spec)
	if !errors.Is(err, ErrUnavailable) || !result.Removed || !h.pod.called("stop") {
		t.Fatalf("result = %+v, %v\n%s", result, err, h.pod)
	}
	if last := h.saved[len(h.saved)-1]; last.Phase != PhaseEnded || last.Outcome == nil {
		t.Errorf("the outcome was not saved before the removal: %+v", last)
	}
}

func TestRunFailedStartKeepsAContainerThatCannotBeLookedAt(t *testing.T) {
	h := newHarness(t)
	h.pod.startErr = "Error: crun: boom"
	h.pod.answer = func(args []string) (Output, error) {
		if args[0] == "container" && h.pod.called("start") {
			return Output{ExitCode: 125, Stderr: []byte("Error: podman is busy")}, nil
		}
		return h.pod.handle(args)
	}
	result, err := h.life.Run(context.Background(), h.spec)
	if !errors.Is(err, ErrUnavailable) || result.Removed || h.pod.called("rm") {
		t.Errorf("result = %+v, %v\n%s", result, err, h.pod)
	}
}

func TestRunKeepsTheRecordOfAContainerThatMayStillRun(t *testing.T) {
	h := newHarness(t)
	h.spec.Timeout = 30 * time.Millisecond
	h.pod.answer = func(args []string) (Output, error) {
		if args[0] == "stop" {
			return Output{ExitCode: 125, Stderr: []byte("Error: cannot stop")}, nil
		}
		return h.pod.handle(args)
	}
	result, err := h.life.Run(context.Background(), h.spec)
	h.pod.end()
	if !errors.Is(err, ErrUnavailable) || result.Removed || h.pod.called("rm") {
		t.Errorf("result = %+v, %v\n%s", result, err, h.pod)
	}
	for _, saved := range h.saved {
		if saved.Phase == PhaseEnded {
			t.Errorf("the attempt was marked ended while its container ran: %+v", saved)
		}
	}
}

func TestRunTimeoutCountsFromBeforeTheStartWhenInspectFails(t *testing.T) {
	h := newHarness(t)
	h.spec.Timeout = 400 * time.Millisecond
	inspects := 0
	h.pod.answer = func(args []string) (Output, error) {
		switch {
		case args[0] == "start":
			time.Sleep(300 * time.Millisecond)
		case args[0] == "container" && args[1] == "inspect":
			if inspects++; inspects == 2 { // the look at the start time, after the check of the limits
				return Output{ExitCode: 125, Stderr: []byte("Error: podman is busy")}, nil
			}
		}
		return h.pod.handle(args)
	}
	begin := time.Now()
	result, err := h.life.Run(context.Background(), h.spec)
	if err != nil || result.Attempt.Abort != AbortTimeout {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if elapsed := time.Since(begin); elapsed > 600*time.Millisecond {
		t.Errorf("the container was stopped after %s: the timeout was granted anew", elapsed)
	}
}

// When the ended container can't be looked at, it may still run: it is asked to stop (by its
// recorded id) before the outcome is given up, and it is not removed.
func TestRunStopsAContainerItCannotInspectAfterTheEnd(t *testing.T) {
	h := newHarness(t)
	h.spec.Timeout = 200 * time.Millisecond
	failing := false
	h.pod.answer = func(args []string) (Output, error) {
		switch {
		case args[0] == "start":
			failing = true
			time.Sleep(300 * time.Millisecond)
			return Output{ExitCode: 125, Stderr: []byte("Error: timed out")}, nil
		case failing && args[0] == "container" && args[1] == "inspect":
			return Output{ExitCode: 125, Stderr: []byte("Error: podman is busy")}, nil
		}
		return h.pod.handle(args)
	}
	_, err := h.life.Run(context.Background(), h.spec)
	if !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("Run = %v, want ErrUnconfirmed", err)
	}
	stopped, removed := false, false
	for _, call := range h.pod.calls {
		stopped = stopped || (call[0] == "stop" && call[len(call)-1] == testID)
		removed = removed || call[0] == "rm"
	}
	if !stopped || removed {
		t.Errorf("podman calls = %v, want a stop of %s and no rm", h.pod.calls, testID)
	}
}
