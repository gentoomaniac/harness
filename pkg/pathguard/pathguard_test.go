package pathguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolve(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"src", "secret", "secret2"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustSymlink(t, outside, filepath.Join(root, "escape"))
	mustSymlink(t, filepath.Join(root, "src"), filepath.Join(root, "alias"))
	mustSymlink(t, filepath.Join(root, "gone"), filepath.Join(root, "dangling"))
	mustSymlink(t, filepath.Join(root, "secret"), filepath.Join(root, "to-secret"))

	guard, err := New(root, []string{filepath.Join(root, "secret"), "relative-deny"})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		path    string
		want    string // relative to root
		wantErr string // part of the expected error; empty means success
	}{
		{name: "relative inside", path: "src/a.go", want: "src/a.go"},
		{name: "root itself", path: ".", want: "."},
		{name: "absolute inside", path: filepath.Join(root, "src"), want: "src"},
		{name: "not yet existing nested", path: "src/new/dir/file.txt", want: "src/new/dir/file.txt"},
		{name: "symlink inside", path: "alias/a.go", want: "src/a.go"},
		{name: "dot dot inside", path: "src/../src/a.go", want: "src/a.go"},
		{name: "dot dot escape", path: "../x", wantErr: "outside the workspace"},
		{name: "deep dot dot escape", path: "src/../../x", wantErr: "outside the workspace"},
		{name: "absolute outside", path: outside, wantErr: "outside the workspace"},
		{name: "symlink escape", path: "escape/file", wantErr: "outside the workspace"},
		{name: "symlink escape not existing", path: "escape/new/file", wantErr: "outside the workspace"},
		{name: "dangling symlink", path: "dangling/file", wantErr: "dangling"},
		{name: "denied", path: "secret/key", wantErr: "denied"},
		{name: "denied itself", path: "secret", wantErr: "denied"},
		{name: "deny matches whole components only", path: "secret2/x", want: "secret2/x"},
		{name: "denied through symlink", path: "to-secret/key", wantErr: "denied"},
		{name: "relative deny not existing", path: "relative-deny/x", wantErr: "denied"},
		{name: "NUL", path: "src/a\x00b", wantErr: "NUL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := guard.Resolve(tt.path)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Resolve(%q) = %q, %v; want error containing %q", tt.path, got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(%q): %v", tt.path, err)
			}
			if want := filepath.Join(root, tt.want); got != want {
				t.Errorf("Resolve(%q) = %q, want %q", tt.path, got, want)
			}
		})
	}
}

func TestResolveFromBase(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guard, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := guard.ResolveFrom(filepath.Join(root, "sub"), "f.txt")
	if err != nil || got != filepath.Join(root, "sub", "f.txt") {
		t.Errorf("ResolveFrom = %q, %v", got, err)
	}
	if _, err := guard.ResolveFrom(filepath.Join(root, "sub"), "../../f.txt"); err == nil {
		t.Error("escape through base: want error")
	}
}

func TestNewWithTrailingSlashRoot(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guard, err := New(root+"/", []string{root + "/secret/"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := guard.Resolve("a.txt"); err != nil || got != filepath.Join(root, "a.txt") {
		t.Errorf("Resolve = %q, %v", got, err)
	}
	if _, err := guard.Resolve("secret/x"); err == nil {
		t.Error("deny with trailing slash: want error")
	}
}

func TestNewErrors(t *testing.T) {
	if _, err := New(filepath.Join(t.TempDir(), "missing"), nil); err == nil {
		t.Error("missing root: want error")
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
