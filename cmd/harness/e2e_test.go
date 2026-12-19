package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The end-to-end tests run the real binary, built once per test run, in temp workspaces.

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "harness-e2e")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "harness")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "go build: %v\n%s", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fakeJob is a project runner: `job.sh run [seconds]` takes that long, `job.sh status` says
// what it is doing, with the run's id last on the line.
const fakeJob = `#!/bin/sh
case $1 in
status)
	if [ -f job.done ]; then echo "STATUS done $(cat job.id)"
	elif [ -f job.id ]; then echo "STATUS running $(cat job.id)"
	else echo "STATUS none -"; fi ;;
run)
	rm -f job.done
	echo "id-$$" > job.id
	sleep "${2:-1}"
	touch job.done
	echo finished ;;
esac
`

const e2eConfig = `[workspace]
root = "."

[commands]
allow = [["echo", "*"], ["false"], ["./job.sh", "*"]]
`

// longSheet has a command, a long job of the given seconds and an edit of greeting.txt.
func longSheet(seconds int) string {
	return fmt.Sprintf(`name: e2e
steps:
  - id: greet
    kind: command
    command: echo hello
    expect: {last_line: '^hello$'}
  - id: job
    kind: long_command
    command: ./job.sh run %d
    status: ./job.sh status
    status_id: 'STATUS \w+ (\S+)'
    fresh: true
    done: '^STATUS done '
    poll: 200ms
    settle: 1s
    timeout: 1m
  - id: fix
    kind: edit
    file: greeting.txt
    old: hello
    new: goodbye
`, seconds)
}

// project is a temp workspace with a config, the fake job and greeting.txt.
type project struct {
	t   *testing.T
	dir string
}

func newProject(t *testing.T) *project {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &project{t: t, dir: dir}
	p.write("harness.toml", e2eConfig, 0o644)
	p.write("job.sh", fakeJob, 0o755)
	p.write("greeting.txt", "hello\n", 0o644)
	return p
}

func (p *project) write(name, content string, mode os.FileMode) string {
	p.t.Helper()
	path := filepath.Join(p.dir, name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		p.t.Fatal(err)
	}
	return path
}

func (p *project) read(name string) string {
	p.t.Helper()
	content, err := os.ReadFile(filepath.Join(p.dir, name))
	if err != nil {
		p.t.Fatal(err)
	}
	return string(content)
}

// harness runs the binary in the project's folder and returns its output and exit code.
func (p *project) harness(args ...string) (stdout, stderr string, code int) {
	p.t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = p.dir
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		p.t.Fatal(err)
	}
	if exitErr != nil {
		code = exitErr.ExitCode()
	}
	return out.String(), errOut.String(), code
}

// runID is the id on the first line ("run <id>") of a run's output.
func runID(t *testing.T, stdout string) string {
	t.Helper()
	first, _, _ := strings.Cut(stdout, "\n")
	id, ok := strings.CutPrefix(first, "run ")
	if !ok {
		t.Fatalf("no run id in the first line of:\n%s", stdout)
	}
	return id
}

func wantContains(t *testing.T, what, text string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(text, fragment) {
			t.Errorf("%s lacks %q:\n%s", what, fragment, text)
		}
	}
}

func TestRunDoneExitsZeroAndShowsTheSteps(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(1), 0o644)
	stdout, stderr, code := p.harness("run", "sheet.yaml")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	runID(t, stdout)
	wantContains(t, "stdout", stdout, "folder ", "[greet] attempt 1 (command)", "[job]   job status done", "[fix] ok", "run ended: done", "result: done, exit code 0")
	if got := p.read("greeting.txt"); got != "goodbye\n" {
		t.Errorf("greeting.txt = %q", got)
	}
}

func TestRunStoppedStepExitsTwoWithTheIncident(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", `name: failing
steps:
  - id: broken
    kind: command
    command: "false"
    on_fail: stop
`, 0o644)
	stdout, _, code := p.harness("run", "sheet.yaml")
	if code != 2 {
		t.Fatalf("exit %d, want 2\n%s", code, stdout)
	}
	wantContains(t, "stdout", stdout, "[broken] failed: expect_failed", "result: stopped, exit code 2", "reason expect_failed", "incidents/01-broken.md", "harness resume")
}

func TestRunEscalatedStepExitsThree(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", `name: failing
steps:
  - id: broken
    kind: command
    command: "false"
    on_fail: escalate
`, 0o644)
	stdout, _, code := p.harness("run", "sheet.yaml")
	if code != 3 {
		t.Fatalf("exit %d, want 3\n%s", code, stdout)
	}
	wantContains(t, "stdout", stdout, "escalated: expect_failed", "result: escalated, exit code 3")
}

func TestDryRunPrintsThePlanAndCreatesNothing(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(1)+`  - id: save
    kind: commit
    files: [greeting.txt]
    message: save it
`, 0o644)
	stdout, _, code := p.harness("run", "sheet.yaml", "--dry-run")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stdout)
	}
	wantContains(t, "plan", stdout, "4 steps", "1. greet (command)", "echo hello", `expect: last_line "^hello$"`,
		"start: ./job.sh run 1", "poll 200ms", `replace "hello" with "goodbye"`,
		"warning: step save is a commit and the config has no [git] author", "harness <harness@localhost>")
	if _, err := os.Stat(filepath.Join(p.dir, "harness")); !os.IsNotExist(err) {
		t.Errorf("dry run made the harness folder: %v", err)
	}
	if got := p.read("greeting.txt"); got != "hello\n" {
		t.Errorf("dry run edited greeting.txt: %q", got)
	}
}

func TestDryRunWithAConfiguredAuthorHasNoWarning(t *testing.T) {
	p := newProject(t)
	p.write("harness.toml", e2eConfig+"\n[git]\nauthor = \"Me <me@example.com>\"\n", 0o644)
	p.write("sheet.yaml", `name: commit
steps:
  - id: save
    kind: commit
    files: [greeting.txt]
    message: save it
`, 0o644)
	stdout, _, code := p.harness("run", "sheet.yaml", "--dry-run")
	if code != 0 || strings.Contains(stdout, "warning") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
}

func TestDryRunWithARefusedCommandExitsOne(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", `name: refused
steps:
  - id: shell
    kind: command
    command: sh -c "echo hi"
`, 0o644)
	stdout, _, code := p.harness("run", "sheet.yaml", "--dry-run")
	if code != 1 {
		t.Fatalf("exit %d\n%s", code, stdout)
	}
	wantContains(t, "plan", stdout, "warning: step shell would be refused")
}

func TestRunVarOverridesTheSheetVar(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", `name: vars
vars: {word: hello}
steps:
  - id: say
    kind: command
    command: echo ${word}
`, 0o644)
	stdout, _, code := p.harness("run", "sheet.yaml", "--var", "word=howdy")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stdout)
	}
	wantContains(t, "stdout", stdout, "$ echo howdy")
}

func TestRunRefusesBadInputWithExitOne(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(1), 0o644)
	for name, args := range map[string][]string{
		"missing sheet":  {"run", "nope.yaml"},
		"bad var":        {"run", "sheet.yaml", "--var", "novalue"},
		"missing config": {"run", "sheet.yaml", "--config", "nope.toml"},
	} {
		_, stderr, code := p.harness(args...)
		if code != 1 || stderr == "" {
			t.Errorf("%s: exit %d, stderr %q", name, code, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(p.dir, "harness", "runs")); err == nil {
		entries, _ := os.ReadDir(filepath.Join(p.dir, "harness", "runs"))
		if len(entries) > 0 {
			t.Errorf("failed starts left run folders: %v", entries)
		}
	}
}

func TestRunWithAModelStepFailsClearlyAndLeavesNoRunFolder(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", `name: model
steps:
  - id: ask
    kind: edit_from_words
    instruction: change the greeting
    files: [greeting.txt]
`, 0o644)
	_, stderr, code := p.harness("run", "sheet.yaml")
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	wantContains(t, "stderr", stderr, "kind edit_from_words is not supported yet")
	entries, _ := os.ReadDir(filepath.Join(p.dir, "harness", "runs"))
	if len(entries) > 0 {
		t.Errorf("run folders left: %v", entries)
	}
}

func TestWorkspaceFlagReplacesTheConfigRoot(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", `name: say
steps:
  - id: say
    kind: command
    command: echo hi
`, 0o644)
	elsewhere := t.TempDir()
	stdout, _, code := p.harness("--workspace", elsewhere, "run", "sheet.yaml")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stdout)
	}
	if entries, _ := os.ReadDir(filepath.Join(elsewhere, "harness", "runs")); len(entries) != 1 {
		t.Errorf("runs in --workspace: %v", entries)
	}
}
