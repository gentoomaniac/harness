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
	if err := CheckLinksBelow(root, []string{filepath.Join(root, "protected")}, nil, 100); err != nil {
		t.Errorf("a tree without hard links: %v", err)
	}
	if err := CheckLinksBelow(root, []string{filepath.Join(root, "protected")}, nil, 2); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("past the limit: %v, want a refusal", err)
	}
	if err := os.Link(file, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinksBelow(root, []string{filepath.Join(root, "protected")}, nil, 100); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Errorf("a file with a second link: %v, want a refusal", err)
	}
}

func TestCheckLinksBelowLetsReadOnlyObjectsThroughWhileEveryNameIsBelowTheStores(t *testing.T) {
	root := t.TempDir()
	objects := filepath.Join(root, ".git", "objects", "ab")
	other := filepath.Join(root, ".git", "objects", "cd")
	for _, dir := range []string{objects, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	folders, stores := []string{filepath.Join(root, ".git")}, []string{filepath.Join(root, ".git", "objects")}
	object := filepath.Join(objects, "readonly")
	if err := os.WriteFile(object, []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(object, filepath.Join(other, "again")); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinksBelow(root, folders, stores, 100); err != nil {
		t.Errorf("two names below the object stores: %v", err)
	}
	if err := CheckLinksBelow(root, folders, nil, 100); err == nil {
		t.Error("a read-only file with two links was let through outside the object stores")
	}

	// a name in the writable workspace is named in the refusal
	alias := filepath.Join(root, "alias")
	if err := os.Link(object, alias); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinksBelow(root, folders, stores, 100); err == nil || !strings.Contains(err.Error(), object) || !strings.Contains(err.Error(), alias) {
		t.Errorf("an object with a name in the workspace: %v, want a refusal naming both paths", err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}

	// a name outside the workspace
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Link(object, outside); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinksBelow(root, folders, stores, 100); err == nil || !strings.Contains(err.Error(), "outside the workspace") || !strings.Contains(err.Error(), "--no-hardlinks") {
		t.Errorf("an object with a name outside the workspace: %v, want a refusal", err)
	}
}

func TestCheckLinksBelowRefusesAWritableObjectWithTwoLinks(t *testing.T) {
	root := t.TempDir()
	objects := filepath.Join(root, ".git", "objects")
	if err := os.MkdirAll(objects, 0o755); err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(objects, "writable")
	if err := os.WriteFile(object, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(object, filepath.Join(objects, "again")); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinksBelow(root, []string{filepath.Join(root, ".git")}, []string{objects}, 100); err == nil {
		t.Error("a writable object with two links was let through")
	}
}
