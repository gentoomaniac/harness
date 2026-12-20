package rundir

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

const (
	workspaceLockFile = "workspace.lock"
	activeFile        = "active.json"
	// maxActiveBytes is the largest active.json ReadActive reads; the harness's own is tiny.
	maxActiveBytes = 1 << 20
)

// WorkspaceLock is the lock that lets one run at a time use containers in a workspace
// (design.md §14, admission). It is an flock on harness/workspace.lock, kept by the process
// until Unlock or its end, so a crash releases it.
type WorkspaceLock struct {
	root string
	file *os.File
}

// LockWorkspace takes the workspace lock, retrying for up to wait (0: once). A lock that is
// held is an error that says so.
func LockWorkspace(root string, wait time.Duration) (*WorkspaceLock, error) {
	lock := &WorkspaceLock{root: root}
	deadline := time.Now().Add(wait)
	for {
		err := lock.take()
		if !errors.Is(err, errWorkspaceBusy) {
			return lock, err
		}
		if !time.Now().Before(deadline) {
			return nil, errors.New("another harness process uses containers in this workspace (harness/workspace.lock is held); one run at a time")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

var errWorkspaceBusy = errors.New("the workspace lock is held")

func (l *WorkspaceLock) take() error {
	if l.file != nil {
		return nil
	}
	folder := HarnessFolder(l.root)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(folder, workspaceLockFile), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open the workspace lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return errWorkspaceBusy
		}
		return fmt.Errorf("lock the workspace: %w", err)
	}
	l.file = file
	return nil
}

// Relock takes the lock again after Unlock, without waiting.
func (l *WorkspaceLock) Relock() error {
	if err := l.take(); err != nil {
		return fmt.Errorf("take the workspace lock again: %w", err)
	}
	return nil
}

// Unlock releases the lock; it does nothing if it is not held.
func (l *WorkspaceLock) Unlock() {
	if l != nil && l.file != nil {
		l.file.Close()
		l.file = nil
	}
}

// WorkspaceLocked reports whether a process holds the workspace lock. It never creates the lock
// file and holds the lock only for the instant of the probe.
func WorkspaceLocked(root string) bool {
	file, err := os.OpenFile(filepath.Join(HarnessFolder(root), workspaceLockFile), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	return false
}

// ActiveContainer is a container that may still be running: its id and the run that made it.
type ActiveContainer struct {
	Run string `json:"run"`
	ID  string `json:"id"`
}

// ReadActive returns the containers harness/active.json lists; no file is none. The caller
// holds the workspace lock.
func ReadActive(root string) ([]ActiveContainer, error) {
	content, err := ReadRegularFile(filepath.Join(HarnessFolder(root), activeFile), maxActiveBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var active []ActiveContainer
	if err := json.Unmarshal(content, &active); err != nil {
		return nil, fmt.Errorf("read %s: %w", activeFile, err)
	}
	return active, nil
}

// WriteActive replaces the list, durably (fsynced before it returns); an empty list removes the
// file. The caller holds the workspace lock.
func WriteActive(root string, active []ActiveContainer) error {
	path := filepath.Join(HarnessFolder(root), activeFile)
	if len(active) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return SyncDir(filepath.Dir(path))
	}
	content, err := json.Marshal(active)
	if err != nil {
		return err
	}
	return WriteFileAtomically(path, append(content, '\n'), 0o600)
}

// AddActive adds a container to the list, durably.
func AddActive(root string, added ActiveContainer) error {
	active, err := ReadActive(root)
	if err != nil {
		return err
	}
	if !slices.Contains(active, added) {
		active = append(active, added)
	}
	return WriteActive(root, active)
}

// RemoveActive removes the container with this id from the list, durably.
func RemoveActive(root, id string) error {
	active, err := ReadActive(root)
	if err != nil {
		return err
	}
	return WriteActive(root, slices.DeleteFunc(active, func(entry ActiveContainer) bool { return entry.ID == id }))
}
