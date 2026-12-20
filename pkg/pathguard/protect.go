package pathguard

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// gitFolder is the name of a repository's own folder: whoever can write there can make git run
// a program (hooks, config), so no path with this component may be edited from outside.
const gitFolder = ".git"

// Protect puts paths (and, for a folder, everything below it) off limits to untrusted edits:
// RelUntrustedEdit refuses them. The sheet's own steps are not affected, they are written by
// the project's owner. A path need not exist yet.
func (g *Guard) Protect(paths ...string) error {
	g.protectMu.Lock()
	defer g.protectMu.Unlock()
	for _, path := range paths {
		resolved, err := resolveSymlinks(joinBase(g.root, path))
		if err != nil {
			return fmt.Errorf("protect %q: %w", path, err)
		}
		if !slices.Contains(g.protected, resolved) {
			g.protected = append(g.protected, resolved)
		}
	}
	return nil
}

// ProtectGlobs is Protect for every file that matches one of the patterns (path.Match syntax,
// relative to the root). The match is made when an edit is checked, so it covers files that
// do not exist yet, which a protected path list taken at the start would miss.
func (g *Guard) ProtectGlobs(patterns ...string) {
	g.protectMu.Lock()
	defer g.protectMu.Unlock()
	g.protectedGlobs = append(g.protectedGlobs, patterns...)
}

// RelUntrustedEdit is Rel for a path that a source the owner does not control wants to edit (a
// fix list, a model): on top of the root and the deny list it refuses any path with a .git
// component and every protected path (see Protect).
func (g *Guard) RelUntrustedEdit(base, path string) (string, error) {
	rel, err := g.Rel(base, path)
	if err != nil {
		return "", err
	}
	return rel, g.CheckUntrustedEdit(rel)
}

// CheckUntrustedEdit applies the extra rules of RelUntrustedEdit to rel, a path below the root
// that Rel returned.
func (g *Guard) CheckUntrustedEdit(rel string) error {
	if slices.Contains(strings.Split(rel, string(filepath.Separator)), gitFolder) {
		return fmt.Errorf("%s is inside a %s folder, which only git may change", rel, gitFolder)
	}
	absolute := filepath.Join(g.root, rel)
	g.protectMu.Lock()
	defer g.protectMu.Unlock()
	for _, pattern := range g.protectedGlobs {
		if ok, _ := path.Match(pattern, filepath.ToSlash(rel)); ok {
			return fmt.Errorf("%s is protected: it matches %q, which the owner lets MCP clients start as a run sheet", rel, pattern)
		}
	}
	for _, protected := range g.protected {
		if isInside(protected, absolute) {
			return fmt.Errorf("%s is protected: the harness's own folder, its config, a run sheet or a verdict is not edited from a fix list or by the model", rel)
		}
	}
	return nil
}
