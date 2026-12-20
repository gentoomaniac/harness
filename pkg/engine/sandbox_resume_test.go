package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/sandbox"
	"github.com/gentoomaniac/harness/pkg/sandbox/sandboxtest"
)

// fakePodman is a sandbox.Runner for tests without a podman: it knows one image and fails
// every other call with a podman-like message, recording what it was asked.
type fakePodman struct {
	calls [][]string
	// imageMissing makes `image inspect` fail like podman does for an unknown image.
	imageMissing bool
}

func (f *fakePodman) Podman(_ context.Context, args ...string) (sandbox.Output, error) {
	f.calls = append(f.calls, args)
	switch {
	case args[0] == "image" && f.imageMissing:
		return sandbox.Output{ExitCode: 125, Stderr: []byte("Error: image not known")}, nil
	case args[0] == "image":
		return sandbox.Output{Stdout: []byte("sha256:" + strings.Repeat("ab", 32) + "\n")}, nil
	}
	return sandbox.Output{ExitCode: 125, Stderr: []byte("Error: the fake podman cannot do that")}, nil
}

func TestSandboxOnWithAMissingImageFailsClosedAtTheStart(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Sandbox = config.Sandbox{Mode: config.SandboxOn, Image: "localhost/nothing:1", Network: config.NetworkNone}
	engine, run := ws.engine(boxedSheet, func(o *Options) { o.SandboxRunner = &fakePodman{imageMissing: true} })
	_, err := engine.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "sandbox_unavailable") || !strings.Contains(err.Error(), "harness sandbox build") {
		t.Fatalf("Run = %v, want sandbox_unavailable naming the build command", err)
	}
	if run.HasState() {
		t.Error("a run that cannot start left a state behind")
	}
}

func TestSandboxOnWithoutPodmanFailsClosed(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Sandbox = config.Sandbox{Mode: config.SandboxOn, Image: "localhost/nothing:1", Network: config.NetworkNone}
	engine, _ := ws.engine(boxedSheet, func(o *Options) { o.SandboxRunner = sandbox.ExecRunner{Binary: "/nonexistent/podman"} })
	if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "sandbox_unavailable") {
		t.Errorf("Run = %v, want sandbox_unavailable", err)
	}
}

func TestSandboxWaiversAreInTheEventsAndTheImageIsPinned(t *testing.T) {
	ws := newWorkspace(t)
	ws.cfg.Sandbox = config.Sandbox{Mode: config.SandboxOn, Image: "localhost/x:1", Network: config.NetworkNone, MemoryMax: 1 << 30, PidsMax: 10, CPUs: 1, TmpMax: 1 << 20, LogMax: 1 << 20}
	podman := &fakePodman{}
	engine, run := ws.engine(`
name: waivers
steps:
  - id: host
    kind: command
    command: echo on the host
    sandbox: off
  - id: open
    kind: command
    command: echo open
    network: host
`, func(o *Options) { o.SandboxRunner = podman })
	outcome := mustRun(t, engine)
	if outcome.Reason != ReasonSandboxUnavailable {
		t.Fatalf("outcome = %+v, want the second step to fail: the fake cannot create containers", outcome)
	}
	events, err := run.ReadEvents()
	if err != nil {
		t.Fatal(err)
	}
	waivers := map[string]string{}
	for _, event := range events {
		if event["type"] == rundir.EventSandboxWaiver {
			waivers[event["step"].(string)] = event["waiver"].(string)
		}
	}
	if waivers["host"] != "sandbox_off" || waivers["open"] != "network_host" || len(waivers) != 2 {
		t.Errorf("waivers = %v", waivers)
	}
	if got := loadState(t, run).Sandbox.Images["localhost/x:1"]; got != strings.Repeat("ab", 32) {
		t.Errorf("pinned image id = %q", got)
	}
	created := false
	for _, call := range podman.calls {
		if call[0] != "create" {
			continue
		}
		created = true
		if !slices.Contains(call, strings.Repeat("ab", 32)) || slices.Contains(call, "localhost/x:1") {
			t.Errorf("create used the tag, not the pinned id: %v", call)
		}
	}
	if !created {
		t.Error("no create call was made")
	}
}

func TestSandboxCrashAtEachPhaseIsCleanedUpAndTheStepRunsAgain(t *testing.T) {
	for _, crashAt := range []sandbox.Phase{sandbox.PhaseLaunching, sandbox.PhaseStarted, sandbox.PhaseReleasing, sandbox.PhaseRunning} {
		t.Run(string(crashAt), func(t *testing.T) {
			ws := sandboxWorkspace(t)
			ws.script(`echo ran >> ran.txt; sleep 1`)
			engine, run := ws.boxed(boxedSheet)
			crash := errors.New("crash")
			engine.hooks.afterContainerPhase = func(phase sandbox.Phase) error {
				if phase == crashAt {
					return crash
				}
				return nil
			}
			if _, err := engine.Run(context.Background()); !errors.Is(err, crash) {
				t.Fatalf("Run = %v, want the crash", err)
			}
			left := loadState(t, run).Sandbox.Container
			if left == nil || left.Phase != crashAt {
				t.Fatalf("the state records %+v, want phase %s", left, crashAt)
			}
			if left.ID != "" {
				if _, err := sandbox.NewClient().Inspect(context.Background(), left.ID); err != nil {
					t.Fatalf("the container is gone before the resume: %v", err)
				}
			}

			resumed := ws.engineOn(run, boxedSheet, func(o *Options) {
				o.ConfigPath = filepath.Join(ws.root, "harness.toml")
				o.SandboxLabels = []string{sandboxtest.TestLabel}
			})
			outcome, err := resumed.Resume(context.Background())
			if err != nil || outcome.Status != rundir.StatusDone {
				t.Fatalf("Resume = %+v, %v", outcome, err)
			}
			if left.ID != "" {
				if _, err := sandbox.NewClient().Inspect(context.Background(), left.ID); !errors.Is(err, sandbox.ErrNotFound) {
					t.Errorf("the crashed attempt's container survived the resume: %v", err)
				}
			}
			state := loadState(t, run)
			if state.Counters["run"].Attempts != 2 || state.Sandbox.Container != nil {
				t.Errorf("counters %+v, container %+v", state.Counters, state.Sandbox.Container)
			}
			wantRuns := 1
			if crashAt == sandbox.PhaseRunning {
				wantRuns = 2 // the first attempt had started: its command ran, and a new attempt runs it again
			}
			if got := strings.Count(ws.read("ran.txt"), "ran"); got != wantRuns {
				t.Errorf("the command ran %d times, want %d", got, wantRuns)
			}
		})
	}
}

func TestSandboxNeverTouchesAContainerItDidNotRecord(t *testing.T) {
	ws := sandboxWorkspace(t)
	image, _ := sandboxtest.Require(t)
	client := sandbox.NewClient()
	// A container with the harness's labels that is in no state file.
	foreign, err := client.Create(context.Background(), []string{
		"--pull", "never", "--name", "harness-test-unrecorded", "--label", sandboxtest.TestLabel,
		"--label", "harness.owner=someone", "--label", "harness.workspace=whatever", image, "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	sandboxtest.RemoveOnCleanup(t, foreign)

	ws.script(`echo hi`)
	engine, _ := ws.boxed(boxedSheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if found, err := client.Inspect(context.Background(), foreign); err != nil || found.Status != "created" {
		t.Errorf("the unrecorded container: %+v, %v", found, err)
	}
}

func TestSandboxRefusesAProtectedFileWithAnotherHardLink(t *testing.T) {
	ws := sandboxWorkspace(t)
	if err := os.Link(filepath.Join(ws.root, "harness.toml"), filepath.Join(ws.root, "alias.toml")); err != nil {
		t.Fatal(err)
	}
	engine, _ := ws.boxed(boxedSheet)
	if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Errorf("Run = %v, want a refusal for the hard link", err)
	}
}

// podman follows a symlink used as a bind source: a protected or hidden path that is a link to a
// file outside the workspace would put that file into the container.
func TestSandboxRefusesAProtectedOrHiddenPathThatIsASymlink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(outside, []byte("private\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, setup := range map[string]func(ws *workspace){
		"config": func(ws *workspace) {
			config := filepath.Join(ws.root, "harness.toml")
			if err := os.Remove(config); err != nil {
				t.Fatal(err)
			}
			symlink(t, outside, config)
		},
		"deny entry": func(ws *workspace) {
			symlink(t, outside, filepath.Join(ws.root, "key"))
			ws.cfg.Workspace.Deny = []string{filepath.Join(ws.root, "key")}
		},
		"folder on the way": func(ws *workspace) {
			symlink(t, filepath.Dir(outside), filepath.Join(ws.root, "dir"))
			ws.cfg.Workspace.Deny = []string{filepath.Join(ws.root, "dir", "private")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws := sandboxWorkspace(t)
			setup(ws)
			engine, run := ws.boxed(boxedSheet)
			if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), "sandbox_unavailable") {
				t.Errorf("Run = %v, want sandbox_unavailable for the symlink", err)
			}
			if run.HasState() {
				t.Error("a refused run saved a state")
			}
		})
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxStepCanOptOut(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`echo on-host > on-host.txt`)
	engine, run := ws.boxed(`
name: optout
steps:
  - id: run
    kind: command
    command: ./t.sh
    sandbox: off
`)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := countType(eventTypes(t, run), rundir.EventContainer); got != 0 {
		t.Errorf("a step with sandbox: off made %d containers", got)
	}
}
