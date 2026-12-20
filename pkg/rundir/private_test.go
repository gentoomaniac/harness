package rundir

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A run folder holds command output, model conversations and incidents: only its owner reads it.
func TestRunFolderIsPrivate(t *testing.T) {
	run, err := Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.SaveState(&State{RunID: run.ID, Status: StatusRunning}); err != nil {
		t.Fatal(err)
	}
	if err := run.AppendEvent(Event{Time: time.Now(), Type: EventRunEnd}); err != nil {
		t.Fatal(err)
	}
	if err := run.Lock(); err != nil {
		t.Fatal(err)
	}
	defer run.Unlock()
	output, err := CreateFile(run.OutputPath("s", 1, ".log"))
	if err != nil {
		t.Fatal(err)
	}
	output.Close()

	err = filepath.WalkDir(run.Dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if entry.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", path, info.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Runs made before run folders were private have loose modes; opening one tightens them, and
// does not follow a link put into the folder.
func TestOpenMakesALegacyRunPrivate(t *testing.T) {
	workspace := t.TempDir()
	run, err := Create(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, run.Path("outputs", "link")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{run.Path("state.json"), run.Path("outputs", "a.log")} {
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{run.Path("outputs"), run.Dir} {
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := Open(workspace, nil, run.ID); err != nil {
		t.Fatal(err)
	}
	want := map[string]os.FileMode{
		run.Dir: 0o700, run.Path("outputs"): 0o700, run.Path("model"): 0o700,
		run.Path("state.json"): 0o600, run.Path("outputs", "a.log"): 0o600,
	}
	for path, mode := range want {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s has mode %v, want %v", path, info.Mode().Perm(), mode)
		}
	}
	if info, _ := os.Stat(outside); info.Mode().Perm() != 0o644 {
		t.Errorf("the file behind a link changed to %v", info.Mode().Perm())
	}
}

func TestOpenLeavesAHardLinkedFileAlone(t *testing.T) {
	workspace := t.TempDir()
	run, err := Create(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(workspace, "tool.sh")
	if err := os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, run.Path("outputs", "tool.sh")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(workspace, nil, run.ID); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("the file's other name outside the run changed to %v", info.Mode().Perm())
	}
}

// Open tightens a folder that a live run may be writing in: its temporary files come and go
// between the listing and the open, which must not fail the open.
func TestOpenToleratesFilesThatVanishWhileItTightensTheFolder(t *testing.T) {
	root := t.TempDir()
	run, err := Create(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			path := filepath.Join(run.Dir, "state.json.tmp")
			if err := os.WriteFile(path, []byte("x"), 0o600); err == nil {
				os.Remove(path)
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for range 2000 {
		if _, err := Open(root, nil, run.ID); err != nil {
			t.Fatalf("Open while a file comes and goes: %v", err)
		}
	}
}
