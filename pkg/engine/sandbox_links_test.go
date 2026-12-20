package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

// A hard link made before the run, anywhere in the writable workspace, is a writable alias of a
// file below .git or below a hidden folder, whatever the mounts say.
func TestSandboxRefusesAHardLinkToAFileBelowAProtectedOrHiddenFolder(t *testing.T) {
	for name, below := range map[string]string{
		"the git folder": ".git/config", "a hidden folder": "private/notes.txt",
	} {
		t.Run(name, func(t *testing.T) {
			ws := sandboxWorkspace(t)
			ws.write("private/notes.txt", "secret\n")
			ws.cfg.Workspace.Deny = []string{filepath.Join(ws.root, "private")}
			if err := os.Link(filepath.Join(ws.root, below), filepath.Join(ws.root, "alias")); err != nil {
				t.Fatal(err)
			}
			engine, _ := ws.boxed(boxedSheet)
			if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "hard links") {
				t.Errorf("Run = %v, want a refusal for the hard link", err)
			}
		})
	}
}

// A repository cloned from a local path shares its read-only objects with the original by hard
// link, so the original has object names outside the workspace: refused. A clone made with
// --no-hardlinks does not, and a run in the original goes on.
func TestSandboxRefusesObjectsSharedByHardLinkWithAnotherPlace(t *testing.T) {
	for _, flag := range []string{"--local", "--no-hardlinks"} {
		t.Run(flag, func(t *testing.T) {
			ws := sandboxWorkspace(t)
			ws.write("a.txt", "a\n")
			ws.git("add", "a.txt")
			ws.git("commit", "-q", "-m", "first")
			clone := filepath.Join(t.TempDir(), "clone")
			if out, err := exec.Command("git", "clone", "-q", flag, ws.root, clone).CombinedOutput(); err != nil {
				t.Fatalf("clone: %v\n%s", err, out)
			}
			ws.script("echo ok")
			engine, _ := ws.boxed(boxedSheet)
			outcome, err := engine.Run(context.Background())
			if flag == "--local" {
				if err == nil || !strings.Contains(err.Error(), "--no-hardlinks") {
					t.Fatalf("Run = %+v, %v; want a refusal that names --no-hardlinks", outcome, err)
				}
				return
			}
			if err != nil || outcome.Status != rundir.StatusDone {
				t.Fatalf("outcome = %+v, %v", outcome, err)
			}
		})
	}
}

// An object file of the repository with a second name elsewhere in the workspace could be
// chmod-ed and overwritten through that name.
func TestSandboxRefusesAnObjectWithAnAliasInTheWorkspace(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.write("a.txt", "a\n")
	ws.git("add", "a.txt")
	ws.git("commit", "-q", "-m", "first")
	objects, err := filepath.Glob(filepath.Join(ws.root, ".git", "objects", "??", "*"))
	if err != nil || len(objects) == 0 {
		t.Fatalf("objects = %v, %v", objects, err)
	}
	alias := filepath.Join(ws.root, "alias")
	if err := os.Link(objects[0], alias); err != nil {
		t.Fatal(err)
	}
	engine, _ := ws.boxed(boxedSheet)
	if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), alias) {
		t.Errorf("Run = %v, want a refusal naming %s", err, alias)
	}
}

// An extra mount that is a link to a hidden folder of the workspace would show it in the
// container, whatever the config check of the lexical paths says.
func TestSandboxRefusesAnExtraMountThatIsASymlinkIntoTheWorkspace(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.write("private/notes.txt", "secret\n")
	ws.cfg.Workspace.Deny = []string{filepath.Join(ws.root, "private")}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(filepath.Join(ws.root, "private"), link); err != nil {
		t.Fatal(err)
	}
	ws.cfg.Sandbox.Mounts = []string{link}
	engine, _ := ws.boxed(boxedSheet)
	if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("Run = %v, want a refusal for the symlink", err)
	}
}
