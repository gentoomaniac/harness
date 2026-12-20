package engine

import (
	"path/filepath"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// protectOwnFiles puts what drives the run off limits to untrusted edits, those of a fix list
// and of the model's edit tool (design.md §7): the workspace's harness/ folder (runs, verdicts,
// backups), the loaded config, the loaded run sheet, the [sandbox] containerfile (the next image
// build runs what it says), the sheets that `then` starts, the fix lists the sheet names and
// every file that matches an [mcp] sheets glob. A fix that could change them would change what
// the harness does next, with the project's authority. Paths with a .git component are refused
// by the guard itself. The list is here and nowhere else; protect adds to it when a name becomes
// known that needed a captured value (the follow-up sheet of an apply_fixes step) or a verdict
// or fix list file appears.
func (e *Engine) protectOwnFiles() error {
	paths := []string{rundir.HarnessFolder(e.opts.Config.Workspace.Root), e.opts.ConfigPath, e.opts.SheetPath, e.opts.Config.Sandbox.Containerfile}
	for _, step := range e.opts.Sheet.Steps {
		if step.Kind != runsheet.KindApplyFixes {
			continue
		}
		// A name that needs a captured value is not known yet; it is protected when its step runs.
		for _, name := range []string{step.Then, step.Fixes} {
			if expanded, err := runsheet.Expand(name, e.vars, nil, false); err == nil && expanded != "" {
				paths = append(paths, e.absolute(expanded))
			}
		}
	}
	// Whatever run starts them, the sheets MCP clients may start are trusted by that list, so no
	// run's fix list or model may rewrite them.
	e.guard.ProtectGlobs(e.opts.Config.MCP.Sheets...)
	return e.protect(paths...)
}

// protect adds paths to those no untrusted edit may touch; empty ones are skipped.
func (e *Engine) protect(paths ...string) error {
	var named []string
	for _, path := range paths {
		if path != "" {
			named = append(named, path)
		}
	}
	return e.guard.Protect(named...)
}

// absolute is path taken relative to the working directory.
func (e *Engine) absolute(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(e.workDir, path)
}
