package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckLinksBelow(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "protected", "deep")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "config")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(folder, "symlink")); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinksBelow([]string{filepath.Join(root, "protected")}, 100); err != nil {
		t.Errorf("a tree without hard links: %v", err)
	}
	if err := CheckLinksBelow([]string{filepath.Join(root, "protected")}, 2); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("past the limit: %v, want a refusal", err)
	}
	if err := os.Link(file, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinksBelow([]string{filepath.Join(root, "protected")}, 100); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Errorf("a file with a second link: %v, want a refusal", err)
	}
}
