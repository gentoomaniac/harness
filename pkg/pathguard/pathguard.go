// Package pathguard decides whether a path is one the harness may read or write: inside the
// workspace root after symlinks are resolved, and not inside a denied folder.
//
// Known limit: a path is checked, then used later, and a symlink swapped in between is not
// caught. Callers that must be safe against that open the file with OpenBeneath (openat2), which
// lets the kernel refuse every symlink on the way.
package pathguard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Guard checks paths against a workspace root and its deny list.
type Guard struct {
	root string
	deny []string

	// rootDir is the workspace root opened once, by OpenRoot, and kept until Close.
	rootMu  sync.Mutex
	rootDir *os.File

	// protected are the paths of Protect, protectedGlobs the patterns of ProtectGlobs.
	protectMu      sync.Mutex
	protected      []string
	protectedGlobs []string
}

// New returns a Guard for root (an existing directory) and deny paths, which stay forbidden
// even inside root. Relative deny paths are relative to root.
func New(root string, deny []string) (*Guard, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("workspace root: %w", err)
	}
	realRoot, err = filepath.Abs(realRoot)
	if err != nil {
		return nil, fmt.Errorf("workspace root: %w", err)
	}
	guard := &Guard{root: realRoot}
	for _, denied := range deny {
		resolved, err := resolveSymlinks(joinBase(realRoot, denied))
		if err != nil {
			return nil, fmt.Errorf("deny path %q: %w", denied, err)
		}
		guard.deny = append(guard.deny, resolved)
	}
	return guard, nil
}

// Resolve is ResolveFrom with the root as base.
func (g *Guard) Resolve(path string) (string, error) {
	return g.ResolveFrom(g.root, path)
}

// ResolveFrom returns the absolute, symlink-free form of path, taken relative to base when it
// is relative. The path need not exist yet: its nearest existing parent is resolved. It fails
// when the result is outside the root or inside a denied path, or when path contains a NUL.
func (g *Guard) ResolveFrom(base, path string) (string, error) {
	if strings.ContainsRune(path, 0) || strings.ContainsRune(base, 0) {
		return "", errors.New("path contains a NUL byte")
	}
	resolved, err := resolveSymlinks(joinBase(base, path))
	if err != nil {
		return "", fmt.Errorf("path %q: %w", path, err)
	}
	if !isInside(g.root, resolved) {
		return "", fmt.Errorf("path %q resolves to %s, outside the workspace %s", path, resolved, g.root)
	}
	for _, denied := range g.deny {
		if isInside(denied, resolved) {
			return "", fmt.Errorf("path %q resolves to %s, inside the denied path %s", path, resolved, denied)
		}
	}
	return resolved, nil
}

// joinBase cleans the path lexically, which resolves ".." before symlinks are looked at. That
// is safe because callers use the cleaned, resolved result and never the original path.
func joinBase(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

// resolveSymlinks resolves the nearest existing parent of path and appends the rest, so a file
// that does not exist yet still gets a checked location.
func resolveSymlinks(path string) (string, error) {
	existing, missing := path, ""
	for {
		real, err := filepath.EvalSymlinks(existing)
		if err == nil {
			return filepath.Join(real, missing), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		// A dangling symlink also reports "not exist"; its target is unknown, so refuse it.
		if _, statErr := os.Lstat(existing); statErr == nil {
			return "", fmt.Errorf("dangling symlink %s", existing)
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", err
		}
		missing = filepath.Join(filepath.Base(existing), missing)
		existing = parent
	}
}

// isInside reports whether path is dir itself or below it.
func isInside(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
