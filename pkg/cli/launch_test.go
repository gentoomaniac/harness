package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

// builtBinary is the harness binary the launch tests start as background processes, made once
// by the first test that needs it.
var (
	binaryOnce sync.Once
	binaryDir  string
	binaryPath string
	binaryErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if binaryDir != "" {
		os.RemoveAll(binaryDir)
	}
	os.Exit(code)
}

// harnessBinary builds cmd/harness.
func harnessBinary(t *testing.T) string {
	t.Helper()
	binaryOnce.Do(func() {
		if binaryDir, binaryErr = os.MkdirTemp("", "harness-cli-test"); binaryErr != nil {
			return
		}
		binaryPath = filepath.Join(binaryDir, "harness")
		output, err := exec.Command("go", "build", "-o", binaryPath, "../../cmd/harness").CombinedOutput()
		if err != nil {
			binaryErr = &buildError{err: err, output: output}
		}
	})
	if binaryErr != nil {
		t.Fatalf("build the harness binary: %v", binaryErr)
	}
	return binaryPath
}

type buildError struct {
	err    error
	output []byte
}

func (b *buildError) Error() string { return b.err.Error() + ": " + string(b.output) }

// launchEnv is a temp workspace with a config and a sheet whose only step cats a marker file.
func launchEnv(t *testing.T) (env Env, root, sheet string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := "[workspace]\nroot = \".\"\n[commands]\nallow = [[\"cat\", \"*\"]]\n[limits]\ntriage = 0\n"
	sheet = "name: launch\nsteps:\n  - id: look\n    kind: command\n    command: cat marker\n    expect: {last_line: '^ok$'}\n"
	for name, content := range map[string]string{"harness.toml": config, "sheet.yaml": sheet} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env = Env{Workspace: root, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Executable: harnessBinary(t)}
	return env, root, filepath.Join(root, "sheet.yaml")
}

// waitForStatus polls the run until its state says status and the process that drove it has let
// go of the run lock: a resume right after the state changes would find the run still driven,
// and the test's folder must not be removed under a process that is still writing.
func waitForStatus(t *testing.T, run *rundir.Run, status rundir.Status) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if state, err := run.LoadState(); err == nil && state.Status == status && !run.Locked() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	state, _ := run.LoadState()
	t.Fatalf("run %s did not reach %s: %+v", run.ID, status, state)
}

func TestLaunchStartsADetachedRunAndReturnsItsID(t *testing.T) {
	env, root, sheet := launchEnv(t)
	if err := os.WriteFile(filepath.Join(root, "marker"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	id, logPath, err := env.Launch(RunArgs{Sheet: sheet})
	if err != nil {
		t.Fatal(err)
	}

	run, err := rundir.Open(root, nil, id)
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, run, rundir.StatusDone)
	if filepath.Dir(logPath) != run.Dir || !strings.HasPrefix(filepath.Base(logPath), "harness-") {
		t.Errorf("log = %s, want a harness-<n>.log in %s", logPath, run.Dir)
	}
}

func TestLaunchReportsASheetThatDoesNotLoad(t *testing.T) {
	env, root, _ := launchEnv(t)
	if _, _, err := env.Launch(RunArgs{Sheet: filepath.Join(root, "missing.yaml")}); err == nil {
		t.Fatal("a missing sheet was launched")
	}
	if ids, _ := rundir.List(root); len(ids) != 0 {
		t.Errorf("a launch that failed left run folders: %v", ids)
	}
}

func TestLaunchResumeContinuesAStoppedRunAndRefusesAFinishedOne(t *testing.T) {
	env, root, sheet := launchEnv(t)
	id, _, err := env.Launch(RunArgs{Sheet: sheet}) // no marker: the step fails and the run stops
	if err != nil {
		t.Fatal(err)
	}
	run, err := rundir.Open(root, nil, id)
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, run, rundir.StatusStopped)
	if err := os.WriteFile(filepath.Join(root, "marker"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := env.LaunchResume(ResumeArgs{RunID: id}); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, run, rundir.StatusDone)

	if _, err := env.LaunchResume(ResumeArgs{RunID: id}); err == nil || !strings.Contains(err.Error(), "cannot be resumed") {
		t.Errorf("resuming a finished run: %v", err)
	}
}

// The refusals of a detached resume come from the parent, before anything is launched: no
// background process, no log.
func TestLaunchResumeRefusesInTheParentWhatItCanSee(t *testing.T) {
	env, root, sheet := launchEnv(t)
	id, _, err := env.Launch(RunArgs{Sheet: sheet}) // no marker: the run stops
	if err != nil {
		t.Fatal(err)
	}
	run, err := rundir.Open(root, nil, id)
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, run, rundir.StatusStopped)
	logsBefore, _ := filepath.Glob(run.Path("harness-*.log"))

	holder, err := rundir.Open(root, nil, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Lock(); err != nil {
		t.Fatal(err)
	}
	if _, err := env.LaunchResume(ResumeArgs{RunID: id}); err == nil || !strings.Contains(err.Error(), "driven by another process") {
		t.Errorf("resume of a driven run: %v", err)
	}
	holder.Unlock()

	if err := os.WriteFile(sheet, []byte("name: changed\nsteps:\n  - id: look\n    kind: command\n    command: cat marker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := env.LaunchResume(ResumeArgs{RunID: id}); err == nil || !strings.Contains(err.Error(), "changed since run") {
		t.Errorf("resume of a run whose sheet changed: %v", err)
	}
	if logsAfter, _ := filepath.Glob(run.Path("harness-*.log")); len(logsAfter) != len(logsBefore) {
		t.Errorf("a refused resume launched a process: logs %v, were %v", logsAfter, logsBefore)
	}
}
