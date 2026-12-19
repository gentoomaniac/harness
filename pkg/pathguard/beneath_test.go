package pathguard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// beneathWorkspace is a workspace with files, symlinks inside and out, and a deny folder.
func beneathWorkspace(t *testing.T) (guard *Guard, root *os.File, dir string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{"src/a.go": "a", "secret/key": "k"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "out"), []byte("out"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "a.go", filepath.Join(dir, "src", "link.go"))
	mustSymlink(t, "src", filepath.Join(dir, "srclink"))
	mustSymlink(t, filepath.Join(outside, "out"), filepath.Join(dir, "escape"))
	guard, err = New(dir, []string{"secret"})
	if err != nil {
		t.Fatal(err)
	}
	root, err = guard.OpenRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { guard.Close() })
	return guard, root, dir
}

func TestOpenBeneath(t *testing.T) {
	_, root, _ := beneathWorkspace(t)
	tests := []struct {
		name string
		rel  string
		fail bool
	}{
		{"a plain file", "src/a.go", false},
		{"a symlink as last part", "src/link.go", true},
		{"a symlink as folder", "srclink/a.go", true},
		{"a symlink out of the root", "escape", true},
		{"dot dot out of the root", "../x", true},
		{"an absolute path", "/etc/passwd", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, err := OpenBeneath(root, tt.rel, os.O_RDONLY, 0)
			if err == nil {
				file.Close()
			}
			if (err != nil) != tt.fail {
				t.Errorf("error = %v, want failure %v", err, tt.fail)
			}
		})
	}
}

func TestOpenBeneathWithoutOpenat2(t *testing.T) {
	_, root, _ := beneathWorkspace(t)
	old := openat2
	openat2 = func(int, string, *unix.OpenHow) (int, error) { return -1, unix.ENOSYS }
	defer func() { openat2 = old }()
	if _, err := OpenBeneath(root, "src/a.go", os.O_RDONLY, 0); !errors.Is(err, ErrNoOpenat2) {
		t.Errorf("error = %v, want ErrNoOpenat2", err)
	}
}

func TestRelChecksTheDenyList(t *testing.T) {
	guard, _, dir := beneathWorkspace(t)
	if rel, err := guard.Rel(dir, "src/a.go"); err != nil || rel != "src/a.go" {
		t.Errorf("rel = %q, %v", rel, err)
	}
	if _, err := guard.Rel(dir, "secret/key"); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("error = %v, want a denied path", err)
	}
}

func TestCheckNoSymlinks(t *testing.T) {
	guard, _, dir := beneathWorkspace(t)
	tests := []struct {
		path string
		fail bool
	}{
		{"src/a.go", false},
		{"src/new.go", false},
		{"src/link.go", true},
		{"srclink/a.go", true},
		{"escape", true},
		{"../x", true},
	}
	for _, tt := range tests {
		if err := guard.CheckNoSymlinks(dir, tt.path); (err != nil) != tt.fail {
			t.Errorf("%s: error = %v, want failure %v", tt.path, err, tt.fail)
		}
	}
}

func TestOpenRootKeepsTheRootItFirstOpened(t *testing.T) {
	guard, root, dir := beneathWorkspace(t)
	// The workspace folder is moved away and another one takes its path.
	if err := os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir + ".moved") })
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "a.go"), []byte("imposter"), 0o644); err != nil {
		t.Fatal(err)
	}
	again, err := guard.OpenRoot()
	if err != nil {
		t.Fatal(err)
	}
	if again != root {
		t.Fatal("OpenRoot opened the root again instead of keeping its fd")
	}
	file, err := OpenBeneath(again, "src/a.go", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	content := make([]byte, 16)
	n, _ := file.Read(content)
	if string(content[:n]) != "a" {
		t.Errorf("read %q through the root fd, want the original file", content[:n])
	}
}

func TestOpenRootRefusesARootThatIsNowASymlink(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "ws")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	guard, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { guard.Close() })
	other := filepath.Join(dir, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, other, root)
	if _, err := guard.OpenRoot(); err == nil {
		t.Fatal("OpenRoot followed a symlink in place of the root")
	}
}
