package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

// A command can create `.git` where the run found none, with a config that names a program git
// runs on the host (here the program that signs a commit). The harness's git must not use it.
func TestSandboxCommitDoesNotUseARepositoryAPlantedAfterTheStart(t *testing.T) {
	ws := sandboxWorkspace(t)
	if err := os.RemoveAll(filepath.Join(ws.root, ".git")); err != nil {
		t.Fatal(err)
	}
	signer := ws.write("sign.sh", "#!/bin/sh\ntouch "+filepath.Join(ws.root, "signer-ran")+"\n")
	if err := os.Chmod(signer, 0o755); err != nil {
		t.Fatal(err)
	}
	ws.script(`
mkdir -p .git/objects .git/refs
echo 'ref: refs/heads/main' > .git/HEAD
printf '[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = ` + signer + `\n' > .git/config
echo changed > file.txt
`)
	engine, run := ws.boxed(`
name: planted
steps:
  - id: plant
    kind: command
    command: ./t.sh
  - id: save
    kind: commit
    files: [file.txt]
    message: planted
`)
	outcome := mustRun(t, engine)
	if outcome.Reason != ReasonRefused {
		t.Fatalf("outcome = %+v", outcome)
	}
	if _, err := os.Stat(filepath.Join(ws.root, "signer-ran")); err == nil {
		t.Error("the planted repository's signing program ran on the host")
	}
	if got := loadState(t, run).Sandbox.Repository; got.GitDir != "" {
		t.Errorf("the run pinned a repository where there was none: %+v", got)
	}
	incident := readFile(t, outcome.Incident)
	if !strings.Contains(incident, "protected-path violation") {
		t.Errorf("the incident does not say why:\n%s", incident)
	}
}

func TestSandboxPinsTheHarnessGitToTheRepositoryFoundAtTheStart(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`echo changed > file.txt`)
	engine, run := ws.boxed(`
name: pinned
steps:
  - id: edit
    kind: command
    command: ./t.sh
  - id: save
    kind: commit
    files: [file.txt]
    message: pinned
`)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	want := filepath.Join(ws.root, ".git")
	if got := loadState(t, run).Sandbox.Repository; got.GitDir != want || got.WorkTree != ws.root {
		t.Errorf("repository = %+v, want %s", got, want)
	}
	pin := strings.Join(engine.gitPin(), " ")
	for _, want := range []string{"GIT_DIR=" + want, "GIT_WORK_TREE=" + ws.root, "GIT_CEILING_DIRECTORIES=" + filepath.Dir(ws.root)} {
		if !strings.Contains(pin, want) {
			t.Errorf("the pin lacks %s: %s", want, pin)
		}
	}
}

// A repository below the workspace root is as dangerous as the root's: a command that writes its
// config could name a program the harness's own git would run on the host.
func TestSandboxProtectsANestedRepository(t *testing.T) {
	ws := sandboxWorkspace(t)
	if err := os.MkdirAll(filepath.Join(ws.root, "vendor", "lib", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws.write("vendor/lib/.git/config", "[core]\n")
	ws.script(`if echo x >> vendor/lib/.git/config 2>/dev/null; then echo nested=WROTE; else echo nested=blocked; fi`)
	engine, run := ws.boxed(boxedSheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if log := readFile(t, run.OutputPath("run", 1, ".log")); !strings.Contains(log, "nested=blocked") {
		t.Errorf("the nested repository's config was writable:\n%s", log)
	}
	if got := readFile(t, filepath.Join(ws.root, "vendor", "lib", ".git", "config")); got != "[core]\n" {
		t.Errorf("the config changed: %q", got)
	}
}
