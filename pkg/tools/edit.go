package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/gentoomaniac/harness/pkg/pathguard"
)

// ReplaceOnce replaces the one occurrence of old in file (relative to workDir) by replacement.
// A symlink inside the workspace is resolved to its target before the file is opened, so the
// target is edited; the file tools of a model refuse links instead (Files).
func ReplaceOnce(ctx context.Context, guard *pathguard.Guard, workDir, file, old, replacement string) error {
	rel, err := guard.Rel(workDir, file)
	if err != nil {
		return err
	}
	return replaceOnceAt(ctx, guard, rel, old, replacement)
}

// replaceOnceAt is ReplaceOnce for rel, a path relative to the workspace root. The file is
// opened with openat2 below a directory fd, so a symlink swapped in after the checks cannot
// redirect the edit. The new content is written to a temp file next to it and renamed over it,
// so the file is whole or untouched, and keeps its mode. If the file changed since it was read,
// the edit is dropped: it was made for content that is no longer there. A cancelled ctx drops
// it too, up to the moment of the rename: a step that timed out must not change a file.
func replaceOnceAt(ctx context.Context, guard *pathguard.Guard, rel, old, replacement string) error {
	root, err := guard.OpenRoot()
	if err != nil {
		return err
	}
	dirRel, name := filepath.Split(rel)
	dir, err := pathguard.OpenBeneath(root, filepath.Clean(dirRel), os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer dir.Close()

	original, err := pathguard.OpenBeneath(dir, name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer original.Close()
	before, err := regularFileState(original)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	content, err := io.ReadAll(original)
	if err != nil {
		return err
	}
	if count := bytes.Count(content, []byte(old)); count != 1 {
		return fmt.Errorf("old text occurs %d times in %s, expected exactly once", count, rel)
	}
	updated := strings.Replace(string(content), old, replacement, 1)

	tempName, err := writeTempFile(dir, name, []byte(updated), before.mode)
	if err != nil {
		return err
	}
	beforeRecheck()
	if err := ensureUnchanged(dir, name, before); err != nil {
		_ = unix.Unlinkat(int(dir.Fd()), tempName, 0)
		return fmt.Errorf("%s: %w", rel, err)
	}
	if err := ctx.Err(); err != nil {
		_ = unix.Unlinkat(int(dir.Fd()), tempName, 0)
		return err
	}
	if err := unix.Renameat(int(dir.Fd()), tempName, int(dir.Fd()), name); err != nil {
		_ = unix.Unlinkat(int(dir.Fd()), tempName, 0)
		return err
	}
	return dir.Sync()
}

// beforeRecheck runs between writing the temp file and looking at the original again; tests
// change the original there.
var beforeRecheck = func() {}

// fileState identifies a version of a file: a swapped file has another inode, a written one
// another size, mtime or ctime.
type fileState struct {
	dev, ino     uint64
	size         int64
	mtime, ctime unix.Timespec
	mode         os.FileMode
}

// regularFileState returns the state of an open file, which must be a regular one.
func regularFileState(file *os.File) (fileState, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return fileState{}, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return fileState{}, errors.New("not a regular file")
	}
	return fileState{
		dev: uint64(stat.Dev), ino: stat.Ino, size: stat.Size, mtime: stat.Mtim, ctime: stat.Ctim,
		mode: os.FileMode(stat.Mode & 0o7777),
	}, nil
}

// ensureUnchanged opens name in dir again and fails if the file is not the one seen before.
func ensureUnchanged(dir *os.File, name string, before fileState) error {
	current, err := pathguard.OpenBeneath(dir, name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("the file went away while it was edited: %w", err)
	}
	defer current.Close()
	after, err := regularFileState(current)
	if err != nil {
		return err
	}
	if after != before {
		return errors.New("the file changed while it was edited; read it again")
	}
	return nil
}

// writeTempFile creates a new file next to name in dir, writes content and syncs it, and returns
// its name. The file is made with O_EXCL and O_NOFOLLOW, so nothing that exists is ever written to.
func writeTempFile(dir *os.File, name string, content []byte, mode os.FileMode) (string, error) {
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return "", err
	}
	tempName := "." + name + ".edit-" + hex.EncodeToString(suffix)
	fd, err := unix.Openat(int(dir.Fd()), tempName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return "", &os.PathError{Op: "create", Path: tempName, Err: err}
	}
	temp := os.NewFile(uintptr(fd), tempName)
	defer temp.Close()
	err = temp.Chmod(mode)
	if err == nil {
		_, err = temp.Write(content)
	}
	if err == nil {
		err = temp.Sync()
	}
	if err != nil {
		_ = unix.Unlinkat(int(dir.Fd()), tempName, 0)
		return "", err
	}
	return tempName, nil
}
