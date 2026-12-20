package pathguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelUntrustedEditRefusesGitAndProtectedPaths(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"harness/runs", "src/.git", "sub"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustSymlink(t, filepath.Join(root, "harness"), filepath.Join(root, "alias"))
	guard, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Protect(filepath.Join(root, "harness"), "harness.toml", "sub/not-yet.json"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path, wantErr string
	}{
		{"src/a.go", ""},
		{"harness2/x", ""},
		{"sub/other.json", ""},
		{".git/config", ".git"},
		{"src/.git/hooks/pre-commit", ".git"},
		{"harness/runs/x/state.json", "protected"},
		{"alias/runs/x/state.json", "protected"},
		{"harness", "protected"},
		{"harness.toml", "protected"},
		{"sub/../harness.toml", "protected"},
		{"sub/not-yet.json", "protected"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			_, err := guard.RelUntrustedEdit(root, tt.path)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("error = %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
			// The trusted variant knows nothing of the extra rules.
			if _, err := guard.Rel(root, tt.path); err != nil {
				t.Errorf("Rel: %v", err)
			}
		})
	}
}

func TestProtectGlobsRefuseMatchingFilesAlsoWhenCreatedLater(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guard, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard.ProtectGlobs("sheets/*.yaml")
	for path, wantErr := range map[string]bool{
		"sheets/new.yaml":  true,
		"sheets/a/b.yaml":  false,
		"other/new.yaml":   false,
		"sheets/notes.txt": false,
	} {
		if _, err := guard.RelUntrustedEdit(root, path); (err != nil) != wantErr {
			t.Errorf("%s: error = %v, want error: %v", path, err, wantErr)
		}
	}
}
