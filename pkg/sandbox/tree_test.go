package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTreeResolve(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside")
	for _, path := range []string{filepath.Join(real, "dir", "file"), outside} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(base, "alias") // the workspace as configured: a link to the real folder
	for link, target := range map[string]string{
		alias:                         real,
		filepath.Join(real, "link"):   outside,
		filepath.Join(real, "inside"): filepath.Join(real, "dir"),
		filepath.Join(base, "reach"):  filepath.Join(real, "dir"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	tree, err := NewTree(alias)
	if err != nil {
		t.Fatal(err)
	}
	if tree.Real != real {
		t.Fatalf("Real = %s, want %s", tree.Real, real)
	}

	got, inside, err := tree.Resolve(filepath.Join(alias, "dir", "file"))
	if want := filepath.Join(real, "dir", "file"); err != nil || !inside || got != want {
		t.Errorf("a plain path = %q, %v, %v; want %q", got, inside, err, want)
	}
	if got, inside, err = tree.Resolve(filepath.Join(real, "dir")); err != nil || !inside || got != filepath.Join(real, "dir") {
		t.Errorf("a path in the real form = %q, %v, %v", got, inside, err)
	}
	for name, path := range map[string]string{
		"link out": filepath.Join(alias, "link"), "link in": filepath.Join(alias, "inside"),
		"link on the way":                      filepath.Join(alias, "inside", "file"),
		"link from outside into the workspace": filepath.Join(base, "reach"),
	} {
		if _, _, err := tree.Resolve(path); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("%s: %v, want a symlink refusal", name, err)
		}
	}
	if _, _, err := tree.Resolve(filepath.Join(alias, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing path: %v", err)
	}
	if _, inside, err := tree.Resolve(outside); err != nil || inside {
		t.Errorf("a path outside: %v, %v", inside, err)
	}
}

// A deny entry given in the real form hides the folder although the workspace is configured
// through a link, and one behind a link is refused.
func TestResolveDeniedThroughALinkedRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "keys"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	tree, err := NewTree(filepath.Join(base, "alias"))
	if err != nil {
		t.Fatal(err)
	}
	dirs, _, err := ResolveDenied(tree, []string{filepath.Join(real, "keys"), filepath.Join(base, "alias", "keys")})
	if err != nil || len(dirs) != 1 || dirs[0] != filepath.Join(real, "keys") {
		t.Errorf("dirs = %v, %v", dirs, err)
	}
	if err := os.Symlink(filepath.Join(real, "keys"), filepath.Join(real, "keys-link")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveDenied(tree, []string{filepath.Join(real, "keys-link")}); err == nil {
		t.Error("a deny entry that is a symlink was accepted")
	}
}

func TestCheckMount(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	tools := filepath.Join(base, "tools")
	for _, dir := range []string{filepath.Join(real, "hidden"), tools} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(base, "alias"):       real,
		filepath.Join(base, "tools-link"):  tools,
		filepath.Join(base, "into-hidden"): filepath.Join(real, "hidden"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	tree, err := NewTree(filepath.Join(base, "alias"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.CheckMount(tools); err != nil {
		t.Errorf("a plain mount: %v", err)
	}
	for name, mount := range map[string]string{
		"symlink":                  filepath.Join(base, "tools-link"),
		"symlink into a workspace": filepath.Join(base, "into-hidden"),
		"inside, real form":        filepath.Join(real, "hidden"),
		"contains the workspace":   base,
		"missing":                  filepath.Join(base, "missing"),
	} {
		if err := tree.CheckMount(mount); err == nil {
			t.Errorf("%s: the mount %s was accepted", name, mount)
		}
	}
}
