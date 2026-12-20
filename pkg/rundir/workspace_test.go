package rundir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceLockIsExclusiveAndReleasable(t *testing.T) {
	root := t.TempDir()
	if WorkspaceLocked(root) {
		t.Fatal("a workspace without a lock file is locked")
	}
	first, err := LockWorkspace(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !WorkspaceLocked(root) {
		t.Error("a held lock is not seen")
	}
	if _, err := LockWorkspace(root, 0); err == nil || !strings.Contains(err.Error(), "one run at a time") {
		t.Errorf("second lock: %v", err)
	}
	started := time.Now()
	if _, err := LockWorkspace(root, 120*time.Millisecond); err == nil || time.Since(started) < 100*time.Millisecond {
		t.Errorf("a lock with a wait gave up after %s: %v", time.Since(started), err)
	}
	first.Unlock()
	if err := first.Relock(); err != nil {
		t.Errorf("relock: %v", err)
	}
	first.Unlock()
	first.Unlock() // a second Unlock does nothing
	if WorkspaceLocked(root) {
		t.Error("the lock was not released")
	}
}

func TestActiveListIsDurableAndEmptyMeansNoFile(t *testing.T) {
	root := t.TempDir()
	if active, err := ReadActive(root); err != nil || active != nil {
		t.Fatalf("no file: %v, %v", active, err)
	}
	if err := os.MkdirAll(HarnessFolder(root), 0o700); err != nil {
		t.Fatal(err)
	}
	one, two := ActiveContainer{Run: "r1", ID: strings.Repeat("a", 64)}, ActiveContainer{Run: "r1", ID: strings.Repeat("b", 64)}
	for _, entry := range []ActiveContainer{one, two, two} {
		if err := AddActive(root, entry); err != nil {
			t.Fatal(err)
		}
	}
	if active, err := ReadActive(root); err != nil || len(active) != 2 {
		t.Errorf("active = %v, %v", active, err)
	}
	if err := RemoveActive(root, one.ID); err != nil {
		t.Fatal(err)
	}
	if active, _ := ReadActive(root); len(active) != 1 || active[0] != two {
		t.Errorf("active = %v", active)
	}
	if err := RemoveActive(root, two.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(HarnessFolder(root), "active.json")); !os.IsNotExist(err) {
		t.Errorf("an empty list left a file: %v", err)
	}
}
