package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
