package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/gentoomaniac/local-harness/pkg/rundir"
	"github.com/gentoomaniac/local-harness/pkg/runsheet"
)

// runEditStep replaces the one occurrence of `old` in the file by `new`, then runs `verify`.
func (e *Engine) runEditStep(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	description := "edit " + step.File
	if err := e.replaceOnce(step.File, step.Old, step.New); err != nil {
		return failed(description, ReasonEditFailed, err.Error()), nil
	}
	if step.Verify == nil {
		return stepResult{Command: description}, nil
	}
	logPath, err := e.artifactPath(step.ID+"-verify", attempt, ".log")
	if err != nil {
		return stepResult{}, err
	}
	return e.runChecked(ctx, step.ID, attempt, step.Verify.Command, step.Timeout.Std(), step.Verify.Expect, logPath)
}

// replaceOnce edits a file inside the workspace. The write goes through a temp file and a
// rename, so the file is whole or untouched; a symlink as target is refused (pathguard's
// known limit: a link swapped in after the check must not be followed).
func (e *Engine) replaceOnce(file, old, replacement string) error {
	path, err := e.guard.ResolveFrom(e.workDir, file)
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file (symlinks are refused)", path)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if count := bytes.Count(content, []byte(old)); count != 1 {
		return fmt.Errorf("old text occurs %d times in %s, expected exactly once", count, file)
	}
	updated := strings.Replace(string(content), old, replacement, 1)
	return rundir.WriteFileAtomically(path, []byte(updated), info.Mode().Perm())
}
