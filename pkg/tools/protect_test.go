package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The model may read what a step names but never edit a protected file or one inside .git, even
// when the sheet names it.
func TestEditToolRefusesProtectedPathsButReadsThem(t *testing.T) {
	ws := newWorkspace(t, ".git/config", "harness.toml", "page.txt")
	if err := os.Mkdir(filepath.Join(ws.root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws.write(".git/config", "[core]\n")
	ws.write("harness.toml", "[workspace]\n")
	ws.write("page.txt", "[page]\n")
	if err := ws.files.Guard.Protect("harness.toml"); err != nil {
		t.Fatal(err)
	}

	for _, file := range []string{".git/config", "harness.toml"} {
		if _, err := call(t, ws.files.ReadExcerpt(), `{"file":"`+file+`"}`); err != nil {
			t.Errorf("read %s: %v", file, err)
		}
		_, err := call(t, ws.files.Edit(), `{"file":"`+file+`","old":"[","new":"{"}`)
		if err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("edit %s: error = %v", file, err)
		}
		if got := ws.readFile(file); strings.Contains(got, "{") {
			t.Errorf("%s was edited: %q", file, got)
		}
	}
	if _, err := call(t, ws.files.Edit(), `{"file":"page.txt","old":"[","new":"{"}`); err != nil {
		t.Errorf("edit of an ordinary file: %v", err)
	}
}
