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
// target is edited; the file tools of a model refuse links instead (Files). A file over
// maxFileBytes is refused.
func ReplaceOnce(ctx context.Context, guard *pathguard.Guard, workDir, file, old, replacement string, maxFileBytes int64) error {
	rel, err := guard.Rel(workDir, file)
	if err != nil {
		return err
	}
	return replaceOnceAt(ctx, guard, rel, maxFileBytes, old, replacement)
}

// replaceOnceAt is ReplaceOnce for rel, a path relative to the workspace root.
func replaceOnceAt(ctx context.Context, guard *pathguard.Guard, rel string, maxFileBytes int64, old, replacement string) error {
	return rewriteAt(ctx, guard, rel, maxFileBytes, func(content []byte) ([]byte, error) {
		return replaceExactlyOnce(content, rel, old, replacement)
	})
}

// replaceExactlyOnce is the edit itself: old must occur once in content.
func replaceExactlyOnce(content []byte, rel, old, replacement string) ([]byte, error) {
	if count := bytes.Count(content, []byte(old)); count != 1 {
		return nil, fmt.Errorf("old text occurs %d times in %s, expected exactly once", count, rel)
	}
	return []byte(strings.Replace(string(content), old, replacement, 1)), nil
}

// openFileBeneath opens rel, a path relative to the workspace root, with openat2 below a
// directory fd, so a symlink swapped in after the checks cannot redirect the access. The caller
// closes both files.
func openFileBeneath(guard *pathguard.Guard, rel string) (dir, file *os.File, name string, err error) {
	root, err := guard.OpenRoot()
	if err != nil {
		return nil, nil, "", err
	}
	dirRel, name := filepath.Split(rel)
	dir, err = pathguard.OpenBeneath(root, filepath.Clean(dirRel), os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, nil, "", err
	}
	file, err = pathguard.OpenBeneath(dir, name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		dir.Close()
		return nil, nil, "", err
	}
	return dir, file, name, nil
}

// rewriteAt replaces the content of rel (relative to the workspace root) by what change returns
// for it. The new content is written to a temp file next to it and renamed over it, so the file
// is whole or untouched, and keeps its mode. If the file changed since it was read, the rewrite
// is dropped: it was made for content that is no longer there. A cancelled ctx drops it too, up
// to the moment of the rename: a step that timed out must not change a file. A file over
// maxBytes is refused; 0 means no limit. An error that is a *syncError says the new content is
// in place already.
func rewriteAt(ctx context.Context, guard *pathguard.Guard, rel string, maxBytes int64, change func(content []byte) ([]byte, error)) error {
	dir, original, name, err := openFileBeneath(guard, rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	defer original.Close()
	before, err := regularFileState(original)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	content, err := readAtMost(original, maxBytes, rel)
	if err != nil {
		return err
	}
	updated, err := change(content)
	if err != nil {
		return err
	}

	tempName, err := writeTempFile(dir, name, updated, before.mode)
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
	if err := syncDir(dir); err != nil {
		return &syncError{err}
	}
	return nil
}

// syncError is the failure to fsync the directory after the rename: the new content is in place
// but may not survive a crash. A caller that counts what it wrote must count this file.
type syncError struct{ err error }

func (e *syncError) Error() string {
	return "the file was replaced, but syncing its folder failed: " + e.err.Error()
}
func (e *syncError) Unwrap() error { return e.err }

// syncDir is replaced by tests to make the fsync fail.
var syncDir = func(dir *os.File) error { return dir.Sync() }

// readAtMost reads all of r, at most maxBytes (0 means no limit): it reads one byte more than
// that, so a file that grows after it was looked at is still caught, and refuses what is longer.
func readAtMost(r io.Reader, maxBytes int64, name string) ([]byte, error) {
	if maxBytes <= 0 {
		return io.ReadAll(r)
	}
	content, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > maxBytes {
		return nil, fmt.Errorf("%s: over the limit of %d bytes", name, maxBytes)
	}
	return content, nil
}

// beforeRecheck runs between writing the temp file and looking at the original again; tests
// change the original there.
var beforeRecheck = func() {}

// fileState identifies a version of a file: a swapped file has another inode, a written one
// another size, mtime or ctime.
type fileState struct {
	dev, ino     uint64
	size         int64
	links        uint64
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
		dev: uint64(stat.Dev), ino: stat.Ino, size: stat.Size, links: uint64(stat.Nlink), mtime: stat.Mtim, ctime: stat.Ctim,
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
