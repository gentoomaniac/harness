package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func planEdits(ws *workspace, maxBytes int64, edits ...Edit) (*EditPlan, error) {
	return PlanEdits(ws.files.Guard, ws.root, edits, maxBytes)
}

func writePlan(ws *workspace, plan *EditPlan) error {
	return plan.Write(context.Background(), ws.files.Guard, 1<<20, func(string) error { return nil })
}

func TestPlanEditsAppliesEditsInOrderPerFileAndWritesNothing(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("a.txt", "one two\n")
	ws.write("b.txt", "three\n")
	plan, err := planEdits(ws, 1<<20,
		Edit{File: "a.txt", Old: "one", New: "1"},
		Edit{File: "b.txt", Old: "three", New: "3"},
		Edit{File: "a.txt", Old: "1 two", New: "1 2"}, // sees the result of the first edit
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := ws.readFile("a.txt") + ws.readFile("b.txt"); got != "one two\nthree\n" {
		t.Fatalf("planning changed a file: %q", got)
	}
	if strings.Join(plan.Files, ",") != "a.txt,b.txt" || string(plan.Original["a.txt"]) != "one two\n" || string(plan.Updated["a.txt"]) != "1 2\n" {
		t.Errorf("plan = %+v", plan)
	}
	if err := writePlan(ws, plan); err != nil {
		t.Fatal(err)
	}
	if got := ws.readFile("a.txt") + ws.readFile("b.txt"); got != "1 2\n3\n" {
		t.Errorf("content = %q", got)
	}
}

func TestPlanEditsFailsWhenOneEditDoesNotFit(t *testing.T) {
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
			_, err := planEdits(ws, 1<<20, Edit{File: "a.txt", Old: "alpha", New: "beta"}, tt.edit)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "edit 2") {
				t.Fatalf("error = %v, want edit 2 with %q", err, tt.want)
			}
			if got := ws.readFile("a.txt"); got != "alpha\n" {
				t.Errorf("a.txt = %q", got)
			}
		})
	}
}

func TestPlanEditsRefusesAFileOverTheLimit(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("big.txt", strings.Repeat("a", 100)+"b")
	if _, err := planEdits(ws, 100, Edit{File: "big.txt", Old: "b", New: "c"}); err == nil || !strings.Contains(err.Error(), "over the limit") {
		t.Errorf("error = %v", err)
	}
}

func TestPlanWriteStopsAtAFileThatChangedAndLeavesTheOthers(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("a.txt", "alpha\n")
	b := ws.write("b.txt", "beta\n")
	plan, err := planEdits(ws, 1<<20, Edit{File: "a.txt", Old: "alpha", New: "1"}, Edit{File: "b.txt", Old: "beta", New: "2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("BETA\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePlan(ws, plan); err == nil || !strings.Contains(err.Error(), "changed since the edits were checked") {
		t.Fatalf("error = %v", err)
	}
	// No undo here: the caller restores from its own backup.
	if got := ws.readFile("a.txt") + ws.readFile("b.txt"); got != "1\nBETA\n" {
		t.Errorf("content = %q", got)
	}
}

func TestPlanWriteStopsWhenTheCallbackFails(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("a.txt", "alpha\n")
	ws.write("b.txt", "beta\n")
	plan, err := planEdits(ws, 1<<20, Edit{File: "a.txt", Old: "alpha", New: "1"}, Edit{File: "b.txt", Old: "beta", New: "2"})
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop after the first file")
	err = plan.Write(context.Background(), ws.files.Guard, 1<<20, func(string) error { return stop })
	if !errors.Is(err, stop) || ws.readFile("a.txt") != "1\n" || ws.readFile("b.txt") != "beta\n" {
		t.Errorf("error = %v, a = %q, b = %q", err, ws.readFile("a.txt"), ws.readFile("b.txt"))
	}
}

func TestWriteBackRestoresContentAndModeOverWhateverIsThere(t *testing.T) {
	ws := newWorkspace(t)
	path := ws.write("run.sh", "changed\n")
	if err := WriteBack(ws.files.Guard, "run.sh", []byte("original\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if got := ws.readFile("run.sh"); got != "original\n" || info.Mode().Perm() != 0o750 {
		t.Errorf("content %q, mode %v", got, info.Mode().Perm())
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := WriteBack(ws.files.Guard, "run.sh", []byte("again\n"), 0o640); err != nil || ws.readFile("run.sh") != "again\n" {
		t.Errorf("a file that is gone is made again: %v", err)
	}
	if err := WriteBack(ws.files.Guard, "link/x.txt", nil, 0o600); err == nil {
		t.Error("a path with no folder was written")
	}
}

func TestWriteBackReplacesASymlinkInsteadOfFollowingIt(t *testing.T) {
	ws := newWorkspace(t)
	target := filepath.Join(ws.outside, "target.txt")
	if err := os.WriteFile(target, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws.link("a.txt", target)
	if err := WriteBack(ws.files.Guard, "a.txt", []byte("restored\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(target); string(got) != "outside\n" {
		t.Errorf("the link was followed: %q", got)
	}
	if info, err := os.Lstat(filepath.Join(ws.root, "a.txt")); err != nil || !info.Mode().IsRegular() {
		t.Errorf("a.txt = %v, %v", info, err)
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
