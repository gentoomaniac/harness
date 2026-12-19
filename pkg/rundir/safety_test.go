package rundir

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunFolderRefusesSymlinksAndDeniedPaths(t *testing.T) {
	outside := realTempDir(t)
	tests := []struct {
		name  string
		setup func(root string)
		deny  func(root string) []string
	}{
		{"harness is a symlink", func(root string) { os.Symlink(outside, filepath.Join(root, "harness")) }, nil},
		{"runs is a symlink", func(root string) {
			os.Mkdir(filepath.Join(root, "harness"), 0o755)
			os.Symlink(outside, filepath.Join(root, "harness", "runs"))
		}, nil},
		{"runs inside a denied path", func(root string) {}, func(root string) []string { return []string{filepath.Join(root, "harness")} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := realTempDir(t)
			tt.setup(root)
			var deny []string
			if tt.deny != nil {
				deny = tt.deny(root)
			}
			if _, err := Create(root, deny); err == nil || !strings.Contains(err.Error(), "runs folder") {
				t.Errorf("Create error = %v", err)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Errorf("something was written outside the workspace: %v", entries)
			}
			if tt.name == "runs inside a denied path" {
				if _, err := os.Lstat(filepath.Join(root, "harness")); err == nil {
					t.Error("the denied folder was created before the check refused it")
				}
			}
		})
	}
}

func TestOpenRefusesASymlinkedRunFolder(t *testing.T) {
	root := realTempDir(t)
	run, err := Create(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "harness", "runs", "link")
	if err := os.Symlink(run.Dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root, nil, "link"); err == nil {
		t.Error("Open followed a symlinked run folder")
	}
}

func TestCheckIn(t *testing.T) {
	run, _ := Create(realTempDir(t), nil)
	if err := run.CheckIn("outputs", run.OutputPath("a", 1, ".log")); err != nil {
		t.Error(err)
	}
	for _, path := range []string{
		run.OutputPath("../x", 1, ".log"), run.OutputPath("a/b", 1, ".log"), run.Path("state.json"),
		filepath.Join(filepath.Dir(run.Dir), "other"), "/etc/passwd",
	} {
		if err := run.CheckIn("outputs", path); err == nil {
			t.Errorf("%s accepted", path)
		}
	}
}

func TestRepairEventsCutsATornLine(t *testing.T) {
	run, _ := Create(realTempDir(t), nil)
	if dropped, err := run.RepairEvents(); err != nil || dropped != 0 {
		t.Fatalf("RepairEvents without a journal = %d, %v", dropped, err)
	}
	if err := run.AppendEvent(Event{Time: time.Now(), Type: EventRunStart}); err != nil {
		t.Fatal(err)
	}
	torn := []byte(`{"type":"step_st`)
	file, _ := os.OpenFile(run.Path(eventsFile), os.O_WRONLY|os.O_APPEND, 0)
	file.Write(torn)
	file.Close()

	events, err := run.ReadEvents()
	if err != nil || len(events) != 1 {
		t.Fatalf("ReadEvents with a torn line = %v, %v", events, err)
	}
	dropped, err := run.RepairEvents()
	if err != nil || dropped != len(torn) {
		t.Fatalf("RepairEvents = %d, %v; want %d", dropped, err, len(torn))
	}
	if err := run.AppendEvent(Event{Time: time.Now(), Type: EventRunEnd}); err != nil {
		t.Fatal(err)
	}
	events, err = run.ReadEvents()
	if err != nil || len(events) != 2 || events[1]["type"] != EventRunEnd {
		t.Errorf("events after the repair = %v, %v", events, err)
	}
}

func TestCheckInRefusesASymlinkedFolderOnTheWay(t *testing.T) {
	outside := realTempDir(t)
	for _, replace := range []string{"outputs", ""} { // the subfolder, or the run folder itself
		run, err := Create(realTempDir(t), nil)
		if err != nil {
			t.Fatal(err)
		}
		path := run.OutputPath("a", 1, ".log")
		victim := run.Path("outputs")
		if replace == "" {
			victim = run.Dir
		}
		moved := victim + ".moved"
		if err := os.Rename(victim, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, victim); err != nil {
			t.Fatal(err)
		}
		if err := run.CheckIn("outputs", path); err == nil {
			t.Errorf("CheckIn accepted a path below a symlinked %q", replace)
		}
	}
}

func TestCreateFileIsExclusiveAndRefusesSymlinks(t *testing.T) {
	run, _ := Create(realTempDir(t), nil)
	path := run.OutputPath("a", 1, ".log")
	file, err := CreateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	if _, err := CreateFile(path); err == nil {
		t.Error("CreateFile overwrote an existing file")
	}
	outside := filepath.Join(realTempDir(t), "target")
	link := run.OutputPath("b", 1, ".log")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateFile(link); err == nil {
		t.Error("CreateFile followed a symlink")
	}
	if _, err := os.Lstat(outside); err == nil {
		t.Error("the symlink target was created")
	}
}

func TestEventsAndLockRefuseSymlinks(t *testing.T) {
	run, _ := Create(realTempDir(t), nil)
	outside := filepath.Join(realTempDir(t), "target")
	for _, name := range []string{eventsFile, lockFile} {
		if err := os.Symlink(outside, run.Path(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := run.AppendEvent(Event{Time: time.Now(), Type: EventRunStart}); err == nil {
		t.Error("AppendEvent followed a symlink")
	}
	if _, err := run.RepairEvents(); err == nil || errors.Is(err, os.ErrNotExist) {
		// a dangling link is not "no journal": it is refused
		t.Errorf("RepairEvents = %v, want a refusal", err)
	}
	if err := run.Lock(); err == nil {
		t.Error("Lock followed a symlink")
	}
	if _, err := os.Lstat(outside); err == nil {
		t.Error("a symlink target was created")
	}
}
