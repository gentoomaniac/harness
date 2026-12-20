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
	if err := CheckLinksBelow([]string{filepath.Join(root, "protected")}, nil, 100); err != nil {
		t.Errorf("a tree without hard links: %v", err)
	}
	if err := CheckLinksBelow([]string{filepath.Join(root, "protected")}, nil, 2); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("past the limit: %v, want a refusal", err)
	}
	if err := os.Link(file, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinksBelow([]string{filepath.Join(root, "protected")}, nil, 100); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Errorf("a file with a second link: %v, want a refusal", err)
	}
}

func TestCheckLinksBelowLetsReadOnlyObjectsThrough(t *testing.T) {
	root := t.TempDir()
	objects := filepath.Join(root, ".git", "objects", "ab")
	if err := os.MkdirAll(objects, 0o755); err != nil {
		t.Fatal(err)
	}
	folders, stores := []string{filepath.Join(root, ".git")}, []string{filepath.Join(root, ".git", "objects")}
	for _, object := range []struct {
		name string
		mode os.FileMode
	}{{"readonly", 0o444}, {"writable", 0o644}} {
		name, mode := object.name, object.mode
		path := filepath.Join(objects, name)
		if err := os.WriteFile(path, []byte("x"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(path, filepath.Join(root, name+".clone")); err != nil {
			t.Fatal(err)
		}
		err := CheckLinksBelow(folders, stores, 100)
		if (name == "readonly") != (err == nil) {
			t.Errorf("a %s object with two links: %v", name, err)
		}
		if name == "readonly" {
			// the same file anywhere else below the folders is not an object
			if err := CheckLinksBelow(folders, nil, 100); err == nil {
				t.Error("a read-only file with two links was let through outside the object stores")
			}
			if err := os.Remove(filepath.Join(root, name+".clone")); err != nil {
				t.Fatal(err)
			}
		}
	}
}
