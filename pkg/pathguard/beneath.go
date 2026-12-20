package pathguard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrNoOpenat2 is returned (wrapped) when the kernel has no openat2(2) (before Linux 5.6). The
// race-free file access cannot be made without it, so callers refuse to touch files.
var ErrNoOpenat2 = errors.New("the kernel has no openat2 (Linux 5.6 or newer is needed); file access by the model is refused")

// openat2 is the system call; tests replace it to see how callers handle a kernel without it.
var openat2 = unix.Openat2

// resolveFlags make openat2 refuse everything that could lead out of the directory it starts
// in: "..", absolute paths, symlinks and magic links like /proc/self/root.
const resolveFlags = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

// Rel returns the symlink-free path of path below the root, in the way ResolveFrom checks it:
// inside the root and outside the deny list. "." is the root itself.
func (g *Guard) Rel(base, path string) (string, error) {
	resolved, err := g.ResolveFrom(base, path)
	if err != nil {
		return "", err
	}
	return filepath.Rel(g.root, resolved)
}

// RelNoSymlinks is Rel for a file that must be reached without any symlink, the file itself
// included, where Rel would follow the link to its target. A path that does not exist is fine.
// The kernel enforces the same again when the file is opened with OpenBeneath.
func (g *Guard) RelNoSymlinks(base, path string) (string, error) {
	rel, err := g.Rel(base, path)
	if err != nil {
		return "", err
	}
	if err := g.CheckNoSymlinks(base, path); err != nil {
		return "", err
	}
	return rel, nil
}

// OpenRoot returns the workspace root as an open directory, the start of every OpenBeneath. The
// root is opened by path once, on the first call, and the same fd is returned from then on, so
// a root or an ancestor swapped for a symlink or another folder later is not followed. The
// caller must not close it; Close does. The first open fails if the path no longer leads to
// the root the guard was made for.
func (g *Guard) OpenRoot() (*os.File, error) {
	g.rootMu.Lock()
	defer g.rootMu.Unlock()
	if g.rootDir != nil {
		return g.rootDir, nil
	}
	dir, err := os.OpenFile(g.root, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	opened, err := dir.Stat()
	if err == nil {
		var configured os.FileInfo
		if configured, err = os.Stat(g.root); err == nil && !os.SameFile(opened, configured) {
			err = fmt.Errorf("workspace root %s changed while it was opened", g.root)
		}
	}
	if err != nil {
		dir.Close()
		return nil, err
	}
	g.rootDir = dir
	return dir, nil
}

// Close closes the root directory OpenRoot opened, if any. Call it when the guard is no longer
// used for file access.
func (g *Guard) Close() error {
	g.rootMu.Lock()
	defer g.rootMu.Unlock()
	dir := g.rootDir
	g.rootDir = nil
	if dir == nil {
		return nil
	}
	return dir.Close()
}

// OpenBeneath opens rel, a path relative to the open directory dir, and fails if any part of
// it is a symlink or leads out of dir, also if one is swapped in while the call runs: the
// kernel checks every step itself. ResolveFrom alone cannot promise that, because a path is
// used after it was checked. flags and perm are those of open(2).
func OpenBeneath(dir *os.File, rel string, flags int, perm uint32) (*os.File, error) {
	if strings.ContainsRune(rel, 0) {
		return nil, errors.New("path contains a NUL byte")
	}
	how := &unix.OpenHow{Flags: uint64(flags | unix.O_CLOEXEC), Mode: uint64(perm), Resolve: resolveFlags}
	fd, err := openat2(int(dir.Fd()), rel, how)
	switch {
	case errors.Is(err, unix.ENOSYS):
		return nil, ErrNoOpenat2
	case err != nil:
		return nil, &os.PathError{Op: "open", Path: rel, Err: err}
	}
	return os.NewFile(uintptr(fd), rel), nil
}

// CheckNoSymlinks fails if a part of path, taken relative to base, is a symlink. ResolveFrom
// follows links, so a link inside the workspace passes it; this is for callers that must not
// let a link's name stand for its target. path must lie inside the root.
func (g *Guard) CheckNoSymlinks(base, path string) error {
	rel, err := filepath.Rel(g.root, joinBase(base, path))
	if err != nil || (rel != "." && !filepath.IsLocal(rel)) {
		return fmt.Errorf("path %q is outside the workspace %s", path, g.root)
	}
	current := g.root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path %q goes through the symlink %s; symlinks are refused", path, current)
		}
	}
	return nil
}
