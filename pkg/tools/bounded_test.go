package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFileRefusesWhatIsOverTheLimitOrHasAnotherName(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("big.txt", strings.Repeat("a", 101))
	ws.write("one.txt", "x\n")
	if err := os.Link(filepath.Join(ws.root, "one.txt"), filepath.Join(ws.root, "two.txt")); err != nil {
		t.Fatal(err)
	}
	ws.write("fine.txt", "ok\n")
	tests := []struct{ file, want string }{
		{"big.txt", "over the limit of 100 bytes"},
		{"two.txt", "2 hard links"},
		{"fine.txt", ""},
	}
	for _, tt := range tests {
		content, err := ReadFile(ws.files.Guard, ws.root, tt.file, 100)
		switch {
		case tt.want == "" && (err != nil || string(content) != "ok\n"):
			t.Errorf("%s: %q, %v", tt.file, content, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%s: error = %v, want %q", tt.file, err, tt.want)
		}
	}
}

func TestReadAtMostCatchesMoreThanTheLimit(t *testing.T) {
	// The reader holds more than the limit although nobody measured it: only the read counts.
	if _, err := readAtMost(strings.NewReader(strings.Repeat("a", 11)), 10, "f"); err == nil {
		t.Error("11 bytes were read with a limit of 10")
	}
	if content, err := readAtMost(strings.NewReader(strings.Repeat("a", 10)), 10, "f"); err != nil || len(content) != 10 {
		t.Errorf("10 bytes with a limit of 10: %d, %v", len(content), err)
	}
}

// failDirSync makes the failOn-th fsync of a folder fail, for the rest of the test.
func failDirSync(t *testing.T, failOn int) {
	t.Helper()
	calls := 0
	syncDir = func(*os.File) error {
		if calls++; calls == failOn {
			return errors.New("disk says no")
		}
		return nil
	}
	t.Cleanup(func() { syncDir = func(dir *os.File) error { return dir.Sync() } })
}

func TestPlanWriteReportsAFolderSyncFailureAfterTheRename(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("a.txt", "alpha\n")
	plan, err := planEdits(ws, 1<<20, Edit{File: "a.txt", Old: "alpha", New: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	failDirSync(t, 1) // the rename of the file worked, the fsync of its folder did not

	if err := writePlan(ws, plan); err == nil || !strings.Contains(err.Error(), "disk says no") {
		t.Fatalf("error = %v", err)
	}
	// The file is replaced although the write failed: the caller restores every file of the
	// plan, not only those whose write succeeded.
	if got := ws.readFile("a.txt"); got != "beta\n" {
		t.Errorf("a.txt = %q", got)
	}
}

func TestEditToolSaysDoneWhenOnlyTheFolderSyncFailed(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.write("a.txt", "foo\n")
	failDirSync(t, 1)

	answer, err := call(t, ws.files.Edit(), `{"file":"a.txt","old":"foo","new":"foo bar"}`)
	if err != nil || !strings.Contains(answer, "edited a.txt") || !strings.Contains(answer, "warning") {
		t.Errorf("answer %q, error %v: the edit is in place, the model must not be told it failed and try again", answer, err)
	}
	if got := ws.readFile("a.txt"); got != "foo bar\n" {
		t.Errorf("a.txt = %q", got)
	}
}

func TestEditToolRefusesAFileOverTheSizeLimit(t *testing.T) {
	ws := newWorkspace(t, "a.txt")
	ws.files.MaxFileBytes = 10
	ws.write("a.txt", "foo "+strings.Repeat("x", 20))
	_, err := call(t, ws.files.Edit(), `{"file":"a.txt","old":"foo","new":"bar"}`)
	if err == nil || !strings.Contains(err.Error(), "over the limit") {
		t.Errorf("error = %v", err)
	}
}
