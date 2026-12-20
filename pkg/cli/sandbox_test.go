package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/images"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/sandbox"
	"github.com/gentoomaniac/harness/pkg/sandbox/sandboxtest"
)

// fakePodman answers `podman` calls from a function and records them.
type fakePodman struct {
	calls  [][]string
	answer func(args []string) sandbox.Output
}

func (f *fakePodman) Podman(_ context.Context, args ...string) (sandbox.Output, error) {
	f.calls = append(f.calls, args)
	return f.answer(args), nil
}

// sandboxEnv is an Env on a workspace with a config that turns the sandbox on with image.
func sandboxEnv(t *testing.T, image string, runner sandbox.Runner, extraConfig string) (Env, *bytes.Buffer, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "harness.toml")
	body := "[workspace]\nroot = \"" + root + "\"\n[sandbox]\nmode = \"on\"\nimage = \"" + image + "\"\n" + extraConfig
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	return Env{Config: configPath, Stdout: &out, Stderr: &out, SandboxRunner: runner}, &out, root
}

func TestSandboxCheckReportsAMissingPodman(t *testing.T) {
	runner := &fakePodman{answer: func([]string) sandbox.Output {
		return sandbox.Output{ExitCode: 127, Stderr: []byte("podman: command not found")}
	}}
	env, out, _ := sandboxEnv(t, "localhost/x:1", runner, "")
	code, err := env.SandboxCheck(context.Background(), SandboxArgs{})
	if err != nil || code != 1 || !strings.Contains(out.String(), "FAIL podman") || !strings.Contains(out.String(), "never installs software") {
		t.Errorf("code %d, err %v, output:\n%s", code, err, out)
	}
}

func TestSandboxCheckSummarisesTheSteps(t *testing.T) {
	runner := &fakePodman{answer: func(args []string) sandbox.Output {
		if args[0] == "info" {
			return sandbox.Output{Stdout: []byte("6.1.4\ttrue\tv2\t/usr/bin/pasta\t[cpu memory pids]\n")}
		}
		return sandbox.Output{Stdout: []byte("sha256:" + strings.Repeat("cd", 32) + "\n")}
	}}
	env, out, root := sandboxEnv(t, "localhost/x:1", runner, "memory_max = \"2G\"\n")
	sheet := filepath.Join(root, "sheet.yaml")
	body := `name: s
steps:
  - {id: build, kind: command, command: make, image: localhost/special:2, network: pasta, pids_max: 7}
  - {id: host, kind: command, command: echo, sandbox: off}
  - {id: note, kind: report}
`
	if err := os.WriteFile(sheet, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	code, err := env.SandboxCheck(context.Background(), SandboxArgs{Sheet: sheet})
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v, output:\n%s", code, err, out)
	}
	for _, want := range []string{
		"ok   podman 6.1.4", "ok   rootless: true", "ok   cgroup v2", "cpu memory pids", "pasta: /usr/bin/pasta",
		"image localhost/x:1: " + strings.Repeat("cd", 32), "image localhost/special:2",
		"build  command  container", "localhost/special:2  pasta    2048M   7",
		"host   command  host (sandbox: off)", "note   report   host (not a command step)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestSandboxCheckFailsForAMissingImage(t *testing.T) {
	runner := &fakePodman{answer: func(args []string) sandbox.Output {
		if args[0] == "info" {
			return sandbox.Output{Stdout: []byte("6.1.4\ttrue\tv2\t\t[cpu memory]\n")}
		}
		return sandbox.Output{ExitCode: 125, Stderr: []byte("Error: image not known")}
	}}
	env, out, _ := sandboxEnv(t, "localhost/x:1", runner, "")
	code, _ := env.SandboxCheck(context.Background(), SandboxArgs{})
	for _, want := range []string{"FAIL image localhost/x:1: not found; run `harness sandbox build`", "FAIL cgroup controllers delegated to you: cpu memory (missing: pids"} {
		if code != 1 || !strings.Contains(out.String(), want) {
			t.Errorf("code %d, output lacks %q:\n%s", code, want, out)
		}
	}
}

func TestSandboxBuildTagsTheBaseImageByContent(t *testing.T) {
	runner := &fakePodman{answer: func([]string) sandbox.Output { return sandbox.Output{Stdout: []byte("built\n")} }}
	env, out, _ := sandboxEnv(t, "localhost/x:1", runner, "")
	env.Config = "" // no config at all: the base image
	t.Chdir(t.TempDir())
	code, err := env.SandboxBuild(context.Background(), SandboxArgs{})
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v:\n%s", code, err, out)
	}
	tag := sandbox.ContentTag(images.BaseContainerfile)
	call := strings.Join(runner.calls[0], " ")
	for _, want := range []string{"build -t localhost/harness-base:" + tag, "-t localhost/harness-base:latest", "-f "} {
		if !strings.Contains(call, want) {
			t.Errorf("podman call %q lacks %q", call, want)
		}
	}
}

func TestSandboxBuildUsesTheProjectsContainerfile(t *testing.T) {
	runner := &fakePodman{answer: func([]string) sandbox.Output { return sandbox.Output{} }}
	env, _, root := sandboxEnv(t, "localhost/harness-base:latest", runner, "containerfile = \"Containerfile.harness\"\n")
	if err := os.WriteFile(filepath.Join(root, "Containerfile.harness"), []byte("FROM localhost/harness-base:latest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, err := env.SandboxBuild(context.Background(), SandboxArgs{}); err != nil || code != 0 {
		t.Fatal(code, err)
	}
	call := strings.Join(runner.calls[0], " ")
	repo := sandbox.ProjectImageRepo(root)
	if !strings.Contains(call, "-t "+repo+":") || !strings.Contains(call, "-f "+filepath.Join(root, "Containerfile.harness")+" "+root) {
		t.Errorf("podman call = %q", call)
	}
}

func TestSandboxCleanRemovesOnlyRecordedContainers(t *testing.T) {
	image, _ := sandboxtest.Require(t)
	client := sandbox.NewClient()
	ctx := context.Background()
	make := func(name, owner string) string {
		id, err := client.Create(ctx, []string{"--pull", "never", "--name", name, "--label", sandboxtest.TestLabel, "--label", sandbox.LabelOwner + "=" + owner, image, "true"})
		if err != nil {
			t.Fatal(err)
		}
		sandboxtest.RemoveOnCleanup(t, id)
		return id
	}
	recorded, busy, foreign := make("harness-test-clean-recorded", "ended"), make("harness-test-clean-busy", "busy"), make("harness-test-clean-foreign", "ended")

	env, out, root := sandboxEnv(t, image, nil, "")
	saveRun := func(id string, container string) *rundir.Run {
		run, err := rundir.CreateAt(root, nil, time.Now().Add(time.Duration(len(id))*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		state := &rundir.State{RunID: run.ID, Status: rundir.StatusStopped, Counters: map[string]rundir.StepCounters{}, StartedAt: time.Now(), Sandbox: &rundir.SandboxState{
			Owner: id, Container: &sandbox.Attempt{Phase: sandbox.PhaseStarted, StepID: "s", Attempt: 1, Owner: id, Name: "harness-test-clean-" + id, ID: container},
		}}
		if err := run.SaveState(state); err != nil {
			t.Fatal(err)
		}
		return run
	}
	endedRun := saveRun("ended", recorded)
	busyRun := saveRun("busy", busy)
	if err := busyRun.Lock(); err != nil {
		t.Fatal(err)
	}
	defer busyRun.Unlock()

	code, err := env.SandboxClean(ctx, SandboxArgs{})
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v:\n%s", code, err, out)
	}
	if _, err := client.Inspect(ctx, recorded); err == nil {
		t.Error("the recorded container of the ended run survived")
	}
	for name, id := range map[string]string{"the container of a run in use": busy, "a container with our labels that no state records": foreign} {
		if found, err := client.Inspect(ctx, id); err != nil || found.Status != "created" {
			t.Errorf("%s was touched: %+v, %v", name, found, err)
		}
	}
	if state := loadStateOf(t, endedRun); state.Sandbox.Container != nil {
		t.Errorf("the record was not cleared: %+v", state.Sandbox.Container)
	}
	if !strings.Contains(out.String(), "in use, skipped") || !strings.Contains(out.String(), "1 container(s) cleaned up, 0 failed") {
		t.Errorf("output:\n%s", out)
	}
}

func loadStateOf(t *testing.T, run *rundir.Run) *rundir.State {
	t.Helper()
	state, err := run.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	return state
}
