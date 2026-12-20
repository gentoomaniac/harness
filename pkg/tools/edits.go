package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gentoomaniac/harness/pkg/pathguard"
)

// Edit is one exact replacement: Old occurs once in File (relative to the working directory) and
// is replaced by New.
type Edit struct {
	File, Old, New string
}

// EditPlan is a list of exact edits checked against the files as they are, not yet written.
// It lets a caller keep the originals somewhere safe before the first byte changes (the
// apply_fixes transaction does).
type EditPlan struct {
	// Files are the files the edits change, relative to the workspace root, in order of first use.
	Files []string
	// Original and Updated hold the content of each file before and after all its edits.
	Original, Updated map[string][]byte
}

// PlanEdits checks all edits and applies them in memory. Edits of one file are applied in order,
// each to the result of the one before, and each `old` must occur exactly once there. An edit
// that does not fit gives an error naming it by number, and nothing else happens. The edits come
// from a fix list, so every path goes through RelUntrustedEdit (no .git folder, nothing
// protected) and every file is read once, at most maxFileBytes.
func PlanEdits(guard *pathguard.Guard, workDir string, edits []Edit, maxFileBytes int64) (*EditPlan, error) {
	plan := &EditPlan{Original: map[string][]byte{}, Updated: map[string][]byte{}}
	for i, edit := range edits {
		rel, err := guard.RelUntrustedEdit(workDir, edit.File)
		if err != nil {
			return nil, fmt.Errorf("edit %d: %w", i+1, err)
		}
		content, seen := plan.Updated[rel]
		if !seen {
			if content, _, err = readBeneath(guard, rel, maxFileBytes, false, time.Time{}); err != nil {
				return nil, fmt.Errorf("edit %d: %w", i+1, err)
			}
			plan.Files = append(plan.Files, rel)
			plan.Original[rel] = content
		}
		if plan.Updated[rel], err = replaceExactlyOnce(content, rel, edit.Old, edit.New); err != nil {
			return nil, fmt.Errorf("edit %d: %w", i+1, err)
		}
	}
	return plan, nil
}

// Write replaces every file by its updated content, each atomically (see rewriteAt), in order.
// It stops at the first failure and does not undo: the files written so far stay, one whose
// folder could not be synced after the rename included, so the caller restores all of Files
// from its own backup. afterWrite is called after each file; its error stops the writing too.
// A file that changed since the plan was made is not written.
func (p *EditPlan) Write(ctx context.Context, guard *pathguard.Guard, maxFileBytes int64, afterWrite func(rel string) error) error {
	for _, rel := range p.Files {
		err := rewriteAt(ctx, guard, rel, maxFileBytes, func(content []byte) ([]byte, error) {
			if !bytes.Equal(content, p.Original[rel]) {
				return nil, errors.New("changed since the edits were checked")
			}
			return p.Updated[rel], nil
		})
		if err != nil {
			return err
		}
		if err := afterWrite(rel); err != nil {
			return err
		}
	}
	return nil
}

// ReadFile returns file (relative to workDir), which must be a regular file with a single name
// and at most maxBytes long, read through the guard like an edit is, but without following a
// symlink anywhere on the way, the file itself included. It is for files that come from outside
// (a verdict, a fix list): a link or a second hard link could tie one to a file elsewhere.
func ReadFile(guard *pathguard.Guard, workDir, file string, maxBytes int64) ([]byte, error) {
	return ReadFileNotBefore(guard, workDir, file, maxBytes, time.Time{})
}

// ReadFileNotBefore is ReadFile for a file that must have been written at or after notBefore (a
// zero time asks for nothing): a verdict that is older than its request answers some other
// question. The time is the modification time of the file that was opened and read, so no
// other file can be swapped in between the check and the read.
func ReadFileNotBefore(guard *pathguard.Guard, workDir, file string, maxBytes int64, notBefore time.Time) ([]byte, error) {
	rel, err := guard.RelNoSymlinks(workDir, file)
	if err != nil {
		return nil, err
	}
	content, _, err := readBeneath(guard, rel, maxBytes, true, notBefore)
	return content, err
}

// ReadWithMode returns the content and the permission bits of rel, a path relative to the
// workspace root that must be a regular file of at most maxBytes. A symlink on the way is
// refused. It is how a file is read that is about to be edited.
func ReadWithMode(guard *pathguard.Guard, rel string, maxBytes int64) ([]byte, os.FileMode, error) {
	return readBeneath(guard, rel, maxBytes, false, time.Time{})
}

// WriteBack makes content, with mode, the content of rel (relative to the workspace root): it is
// written to a temp file next to it and renamed over it, so the file is whole or untouched. Unlike
// an edit it asks nothing of what is there now (it may have been changed or be gone), which is
// what putting a backup back needs. A symlink on the way is refused; the file's own name is
// replaced, link or not.
func WriteBack(guard *pathguard.Guard, rel string, content []byte, mode os.FileMode) error {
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
	tempName, err := writeTempFile(dir, name, content, mode)
	if err != nil {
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

// readBeneath returns the content and mode of rel, a path relative to the workspace root, which
// must be a regular file of at most maxBytes, with one hard link if singleLink is set, and not
// modified before notBefore unless that is the zero time.
func readBeneath(guard *pathguard.Guard, rel string, maxBytes int64, singleLink bool, notBefore time.Time) ([]byte, os.FileMode, error) {
	dir, file, _, err := openFileBeneath(guard, rel)
	if err != nil {
		return nil, 0, err
	}
	defer dir.Close()
	defer file.Close()
	state, err := regularFileState(file)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", rel, err)
	}
	if singleLink && state.links != 1 {
		return nil, 0, fmt.Errorf("%s: has %d hard links; a file from outside must have exactly one name", rel, state.links)
	}
	if modified := time.Unix(state.mtime.Unix()); modified.Before(notBefore) {
		return nil, 0, fmt.Errorf("%s: was last modified at %s, before %s: it is older than what it answers", rel, modified.UTC().Format(time.RFC3339Nano), notBefore.UTC().Format(time.RFC3339Nano))
	}
	content, err := readAtMost(file, maxBytes, rel)
	return content, state.mode, err
}
