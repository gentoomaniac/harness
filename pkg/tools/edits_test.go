package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func applyEdits(ws *workspace, maxBytes int64, edits ...Edit) (func() error, error) {
	return ApplyEdits(context.Background(), ws.files.Guard, ws.root, edits, maxBytes)
}

func TestApplyEditsChangesEveryFileAndUndoRestoresThem(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("a.txt", "one two\n")
	ws.write("b.txt", "three\n")
	undo, err := applyEdits(ws, 1<<20,
		Edit{File: "a.txt", Old: "one", New: "1"},
		Edit{File: "b.txt", Old: "three", New: "3"},
		Edit{File: "a.txt", Old: "1 two", New: "1 2"}, // sees the result of the first edit
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := ws.readFile("a.txt") + ws.readFile("b.txt"); got != "1 2\n3\n" {
		t.Fatalf("content = %q", got)
	}
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	if got := ws.readFile("a.txt") + ws.readFile("b.txt"); got != "one two\nthree\n" {
		t.Errorf("after undo = %q", got)
	}
}

func TestApplyEditsChangesNothingWhenOneEditDoesNotFit(t *testing.T) {
	tests := []struct {
		name, want string
		edit       Edit
	}{
		{"old text missing", "occurs 0 times", Edit{File: "b.txt", Old: "zzz", New: "x"}},
		{"old text twice", "occurs 2 times", Edit{File: "b.txt", Old: "x", New: "y"}},
		{"no such file", "no such file", Edit{File: "nope.txt", Old: "a", New: "b"}},
		{"outside the workspace", "outside", Edit{File: "../elsewhere.txt", Old: "a", New: "b"}},
		{"denied folder", "denied", Edit{File: "secret/key.txt", Old: "a", New: "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := newWorkspace(t)
			ws.write("a.txt", "alpha\n")
			ws.write("b.txt", "x and x\n")
			ws.write("secret/key.txt", "a\n")
			undo, err := applyEdits(ws, 1<<20, Edit{File: "a.txt", Old: "alpha", New: "beta"}, tt.edit)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "edit 2") {
				t.Fatalf("error = %v, want edit 2 with %q", err, tt.want)
			}
			if undo != nil {
				t.Error("undo must be nil on an error")
			}
			if got := ws.readFile("a.txt"); got != "alpha\n" {
				t.Errorf("a.txt = %q, the first edit must not be applied", got)
			}
		})
	}
}

func TestApplyEditsRefusesAFileOverTheLimit(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("big.txt", strings.Repeat("a", 100)+"b")
	if _, err := applyEdits(ws, 100, Edit{File: "big.txt", Old: "b", New: "c"}); err == nil || !strings.Contains(err.Error(), "over the limit") {
		t.Errorf("error = %v", err)
	}
}

func TestApplyEditsPutsBackTheFilesWrittenWhenALaterWriteFails(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("a.txt", "alpha\n")
	b := ws.write("b.txt", "beta\n")
	calls := 0
	beforeRecheck = func() {
		if calls++; calls == 2 { // while b.txt is written, somebody changes it
			if err := os.WriteFile(b, []byte("BETA\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
	}
	defer func() { beforeRecheck = func() {} }()

	_, err := applyEdits(ws, 1<<20, Edit{File: "a.txt", Old: "alpha", New: "1"}, Edit{File: "b.txt", Old: "beta", New: "2"})
	if err == nil || !strings.Contains(err.Error(), "changed while it was edited") {
		t.Fatalf("error = %v", err)
	}
	if got := ws.readFile("a.txt") + ws.readFile("b.txt"); got != "alpha\nBETA\n" {
		t.Errorf("content = %q: a.txt must be back, b.txt is what the other writer left", got)
	}
	entries, _ := filepath.Glob(filepath.Join(ws.root, ".*"))
	if len(entries) != 0 {
		t.Errorf("leftover temp files: %v", entries)
	}
}

func TestApplyEditsUndoDoesNotOverwriteLaterChanges(t *testing.T) {
	ws := newWorkspace(t)
	a := ws.write("a.txt", "alpha\n")
	undo, err := applyEdits(ws, 1<<20, Edit{File: "a.txt", Old: "alpha", New: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, []byte("gamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := undo(); err == nil || !strings.Contains(err.Error(), "not restored") {
		t.Errorf("undo error = %v", err)
	}
	if got := ws.readFile("a.txt"); got != "gamma\n" {
		t.Errorf("a.txt = %q", got)
	}
}

func (w *workspace) readFile(name string) string {
	w.t.Helper()
	content, err := os.ReadFile(filepath.Join(w.root, name))
	if err != nil {
		w.t.Fatal(err)
	}
	return string(content)
}
