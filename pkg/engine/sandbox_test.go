package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/sandbox"
	"github.com/gentoomaniac/harness/pkg/sandbox/sandboxtest"
)

// sandboxWorkspace is a workspace whose commands run in containers of the test image. It skips
// the test without podman or a local base image.
func sandboxWorkspace(t *testing.T) *workspace {
	t.Helper()
	image, _ := sandboxtest.Require(t)
	ws := newWorkspace(t)
	ws.cfg.Sandbox = config.Sandbox{
		Mode: config.SandboxOn, Backend: config.BackendPodman, Image: image, Network: config.NetworkNone,
		MemoryMax: 256 << 20, PidsMax: 100, CPUs: 1, TmpMax: 64 << 20, LogMax: 1 << 20,
	}
	ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"./t.sh"}, []string{"./t.sh", "*"})
	ws.write("harness.toml", "# the config\n")
	ws.gitInit()
	return ws
}

// script writes t.sh, the one command the sandbox tests run.
func (w *workspace) script(body string) {
	w.t.Helper()
	path := w.write("t.sh", "#!/bin/sh\n"+body+"\n")
	if err := os.Chmod(path, 0o755); err != nil {
		w.t.Fatal(err)
	}
}

// boxed makes an engine that runs in containers labelled as test containers, and removes every
// container the run records, by id, when the test ends.
func (w *workspace) boxed(sheetYAML string, mods ...func(*Options)) (*Engine, *rundir.Run) {
	w.t.Helper()
	mods = append(mods, func(o *Options) {
		o.ConfigPath = filepath.Join(w.root, "harness.toml")
		o.SandboxLabels = []string{sandboxtest.TestLabel}
	})
	engine, run := w.engine(sheetYAML, mods...)
	w.removeRecordedContainers(run)
	return engine, run
}

// removeRecordedContainers removes, at the end of the test, the container the run's state
// records (a crash test leaves one) and the ones its events name.
func (w *workspace) removeRecordedContainers(run *rundir.Run) {
	w.t.Cleanup(func() {
		client := sandbox.NewClient()
		if state, err := run.LoadState(); err == nil && state.Sandbox != nil && state.Sandbox.Container != nil && state.Sandbox.Container.ID != "" {
			_ = client.Remove(context.Background(), state.Sandbox.Container.ID)
		}
		if events, err := run.ReadEvents(); err == nil {
			for _, event := range events {
				if id, _ := event["id"].(string); event["type"] == rundir.EventContainer && id != "" {
					_ = client.Remove(context.Background(), id)
				}
			}
		}
	})
}

const boxedSheet = `
name: boxed
steps:
  - id: run
    kind: command
    command: ./t.sh
    expect: {exit_code: 0}
`

func TestSandboxStepRunsInAContainerAndLeavesFilesOwnedByTheUser(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`echo "uid=$(id -u)"; echo "cwd=$PWD"; echo "home=$HOME"; echo made > made.txt; echo to-stderr >&2`)
	engine, run := ws.boxed(boxedSheet)

	started := time.Now()
	outcome := mustRun(t, engine)
	t.Logf("a one-step run in a container took %s", time.Since(started))
	if outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	info, err := os.Stat(filepath.Join(ws.root, "made.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if owner := info.Sys().(*syscall.Stat_t).Uid; int(owner) != os.Getuid() {
		t.Errorf("made.txt is owned by uid %d, want %d", owner, os.Getuid())
	}
	log := readFile(t, run.OutputPath("run", 1, ".log"))
	for _, want := range []string{"uid=" + strconv.Itoa(os.Getuid()), "cwd=" + ws.root, "home=/tmp", "to-stderr"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "stdout F") {
		t.Errorf("the log is not decoded:\n%s", log)
	}
	state := loadState(t, run)
	if state.Sandbox == nil || state.Sandbox.Owner == "" || state.Sandbox.Container != nil || len(state.Sandbox.Images) != 1 {
		t.Errorf("sandbox state = %+v", state.Sandbox)
	}
	types := eventTypes(t, run)
	if countType(types, rundir.EventSandbox) != 1 || countType(types, rundir.EventContainer) != 1 {
		t.Errorf("events = %v", types)
	}
	if out, _ := exec.Command("podman", "ps", "-a", "--filter", "label=harness.owner="+state.Sandbox.Owner, "--format", "{{.ID}}").Output(); len(out) > 0 {
		t.Errorf("containers of the run are left: %s", out)
	}
}

func TestSandboxBoundaries(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.write("secret", "top secret\n")
	if err := os.MkdirAll(filepath.Join(ws.root, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws.write("fix.json", "{}")
	// Each probe prints NAME=blocked when the operation fails and NAME=WROTE when it works.
	ws.script(`
try() { name=$1; shift; if "$@" 2>/dev/null; then echo "$name=WROTE"; else echo "$name=blocked"; fi; }
try outside sh -c 'echo x > /etc/escaped'
try under_home sh -c 'echo x > /root/escaped'
try git_hook sh -c 'echo x > .git/hooks/pre-commit'
try git_config sh -c 'echo x >> .git/config'
try config sh -c 'echo x >> harness.toml'
try sheet sh -c 'echo x >> sheet.yaml'
try state sh -c 'cat harness/runs/*/state.json'
try harness_dir sh -c 'echo x > harness/new'
try secret sh -c 'test -s secret'
try network sh -c 'wget -q -T 2 -O /dev/null http://127.0.0.1:11434/'
try workspace_write sh -c 'echo x > ok.txt'
echo x > /tmp/container-private-marker
echo "secret_size=$(wc -c < secret)"
`)
	engine, run := ws.boxed(boxedSheet, func(o *Options) { o.SheetPath = filepath.Join(ws.root, "sheet.yaml") })
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	log := readFile(t, run.OutputPath("run", 1, ".log"))
	t.Logf("probe output:\n%s", log)
	for _, name := range []string{"outside", "under_home", "git_hook", "git_config", "config", "sheet", "state", "harness_dir", "secret", "network"} {
		if !strings.Contains(log, name+"=blocked") {
			t.Errorf("%s was not blocked", name)
		}
	}
	if !strings.Contains(log, "workspace_write=WROTE") || !strings.Contains(log, "secret_size=0") {
		t.Errorf("the workspace is not writable or the secret is not empty:\n%s", log)
	}
	for _, path := range []string{"/etc/escaped", "/tmp/container-private-marker", filepath.Join(ws.root, ".git", "hooks", "pre-commit")} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s exists on the host", path)
		}
	}
	if got := readFile(t, filepath.Join(ws.root, "harness.toml")); got != "# the config\n" {
		t.Errorf("harness.toml = %q", got)
	}
	if got := readFile(t, filepath.Join(ws.root, "secret")); got != "top secret\n" {
		t.Errorf("the secret changed: %q", got)
	}
}

func TestSandboxLeavesNoBackgroundProcessBehind(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`setsid sleep 311 & echo started`)
	engine, _ := ws.boxed(boxedSheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if out, _ := exec.Command("pgrep", "-fx", "sleep 311").Output(); len(out) > 0 {
		t.Errorf("the background process outlived its step: %s", out)
	}
}

func TestSandboxMemoryLimitIsAResourceLimit(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`exec head -c 200000000 /dev/zero > /tmp/big`)
	engine, _ := ws.boxed(`
name: oom
steps:
  - id: run
    kind: command
    command: ./t.sh
    memory_max: 64M
`)
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusStopped || outcome.Reason != ReasonResourceLimit {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestSandboxLogOverLogMaxFailsTheStep(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.cfg.Sandbox.LogMax = 100 << 10
	ws.script(`yes "a line that fills the log"`)
	engine, run := ws.boxed(`
name: noisy
steps:
  - id: run
    kind: command
    command: ./t.sh
    timeout: 60s
    expect: {not_contains: 'FAIL'}
`)
	started := time.Now()
	outcome := mustRun(t, engine)
	t.Logf("stopping the noisy command took %s", time.Since(started))
	if outcome.Status != rundir.StatusStopped || outcome.Reason != ReasonResourceLimit {
		t.Fatalf("outcome = %+v", outcome)
	}
	info, err := os.Stat(run.OutputPath("run", 1, ".log"))
	if err != nil || info.Size() > 1<<20 || info.Mode().Perm() != 0o600 {
		t.Errorf("log: %v, %v", info, err)
	}
}

func TestSandboxTimeoutStopsTheContainer(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`sleep 300`)
	engine, _ := ws.boxed(`
name: slow
steps:
  - id: run
    kind: command
    command: ./t.sh
    timeout: 1s
`)
	started := time.Now()
	outcome := mustRun(t, engine)
	t.Logf("the timeout took %s", time.Since(started))
	if outcome.Reason != ReasonTimeout {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestSandboxLimitThatDoesNotHoldStopsTheStepBeforeTheCommandRuns(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`touch ran`)
	engine, _ := ws.boxed(boxedSheet)
	engine.hooks.tuneLifecycle = func(life *sandbox.Lifecycle) { life.CgroupRoot = t.TempDir() }
	outcome := mustRun(t, engine)
	if outcome.Reason != ReasonSandboxUnavailable {
		t.Fatalf("outcome = %+v", outcome)
	}
	if _, err := os.Stat(filepath.Join(ws.root, "ran")); err == nil {
		t.Error("the command ran although its limits were not verified")
	}
}
