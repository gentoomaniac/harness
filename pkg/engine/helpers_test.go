package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// wrapperEnv makes the test binary act as the harness binary's `_job` command.
const wrapperEnv = "ENGINE_TEST_JOB_WRAPPER"

func TestMain(m *testing.M) {
	if os.Getenv(wrapperEnv) != "" {
		os.Exit(execx.RunJobWrapper(os.Args[2:])) // os.Args is [binary, "_job", flags...]
	}
	if os.Getenv(mcpServerEnv) != "" {
		if err := runTestMCPServer(); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// workspace is a temp workspace root with the fake runner in it.
type workspace struct {
	t    *testing.T
	root string
	cfg  *config.Config
}

func newWorkspace(t *testing.T) *workspace {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("testdata/fakerun.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fakerun.sh"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Workspace: config.Workspace{Root: root, Deny: []string{filepath.Join(root, "secret")}},
		Commands: config.Commands{Allow: [][]string{
			{"echo", "*"}, {"true"}, {"false"}, {"cat", "*"}, {"rm", "*"}, {"./fakerun.sh", "*"}, {"git", "log", "*"},
		}},
		Limits: config.Limits{Triage: 1, OutputLines: 40, OutputBytes: 4096, ToolCallsPerResponse: 8, ToolCalls: 24, ModelCallTimeout: config.Duration(time.Minute), FixesPerRound: 20, FixBytes: 1 << 20},
		Git:    config.Git{Author: "Test <test@example.com>"},
	}
	return &workspace{t: t, root: root, cfg: cfg}
}

func (w *workspace) write(name, content string) string {
	w.t.Helper()
	path := filepath.Join(w.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
	return path
}

func (w *workspace) read(name string) string {
	w.t.Helper()
	content, err := os.ReadFile(filepath.Join(w.root, name))
	if err != nil {
		w.t.Fatal(err)
	}
	return string(content)
}

// engine writes the sheet next to the workspace and returns an engine on a new run.
func (w *workspace) engine(sheetYAML string, mods ...func(*Options)) (*Engine, *rundir.Run) {
	w.t.Helper()
	run, err := rundir.Create(w.root, w.cfg.Workspace.Deny)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.engineOn(run, sheetYAML, mods...), run
}

// engineOn returns an engine for an existing run folder (to resume it).
func (w *workspace) engineOn(run *rundir.Run, sheetYAML string, mods ...func(*Options)) *Engine {
	w.t.Helper()
	sheetPath := filepath.Join(w.root, "sheet.yaml")
	if err := os.WriteFile(sheetPath, []byte(sheetYAML), 0o644); err != nil {
		w.t.Fatal(err)
	}
	sheet, err := runsheet.Parse([]byte(sheetYAML), nil)
	if err != nil {
		w.t.Fatal(err)
	}
	opts := Options{
		Config: w.cfg, Sheet: sheet, SheetPath: sheetPath, Run: run, Version: "test",
		Self: os.Args[0], JobEnv: []string{wrapperEnv + "=1", "GORACE=atexit_sleep_ms=0"},
		AliveInterval: 20 * time.Millisecond,
	}
	for _, mod := range mods {
		mod(&opts)
	}
	engine, err := New(opts)
	if err != nil {
		w.t.Fatal(err)
	}
	return engine
}

func mustRun(t *testing.T, e *Engine) Outcome {
	t.Helper()
	outcome, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func loadState(t *testing.T, run *rundir.Run) *rundir.State {
	t.Helper()
	state, err := run.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// eventTypes returns the types of the run's events, in order.
func eventTypes(t *testing.T, run *rundir.Run) []string {
	t.Helper()
	events, err := run.ReadEvents()
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, event := range events {
		types = append(types, event["type"].(string))
	}
	return types
}

func countType(types []string, want string) int {
	count := 0
	for _, got := range types {
		if got == want {
			count++
		}
	}
	return count
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// fakeTriager answers from a list and records its inputs.
type fakeTriager struct {
	mu        sync.Mutex
	decisions []TriageDecision
	inputs    []TriageInput
}

func (f *fakeTriager) Triage(_ context.Context, input TriageInput) (TriageDecision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, input)
	if len(f.decisions) == 0 {
		return TriageDecision{Decision: DecisionEscalate, Notes: "no more answers"}, nil
	}
	decision := f.decisions[0]
	f.decisions = f.decisions[1:]
	return decision, nil
}

func (f *fakeTriager) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.inputs)
}

// gitInit makes the workspace a git repository with an identity.
func (w *workspace) gitInit() {
	w.t.Helper()
	for _, args := range [][]string{
		{"init", "-q"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.com"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = w.root
		if out, err := cmd.CombinedOutput(); err != nil {
			w.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func (w *workspace) git(args ...string) string {
	w.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = w.root
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// addFlakyScript adds ./flaky.sh to the workspace and the allowlist: it fails on the first call
// and passes on every later one.
func (w *workspace) addFlakyScript() {
	w.t.Helper()
	w.cfg.Commands.Allow = append(w.cfg.Commands.Allow, []string{"./flaky.sh"})
	path := w.write("flaky.sh", "#!/bin/sh\nif [ -f seen ]; then echo ok; else touch seen; echo first; exit 1; fi\n")
	if err := os.Chmod(path, 0o755); err != nil {
		w.t.Fatal(err)
	}
}
