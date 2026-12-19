package engine

import (
	"context"
	"os"
	"strings"
	"testing"
)

// The artifact folders are checked for symlinks, not only lexically.
func TestArtifactFolderThatBecameASymlinkIsRefused(t *testing.T) {
	ws := newWorkspace(t)
	engine, run := ws.engine("name: s\nsteps:\n  - id: a\n    kind: command\n    command: echo hi\n")
	outside := t.TempDir()
	if err := os.Rename(run.Path("outputs"), run.Path("outputs.moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, run.Path("outputs")); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("Run error = %v", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("something was written through the symlink: %v", entries)
	}
}
