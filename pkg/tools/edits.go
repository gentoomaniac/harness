package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/gentoomaniac/harness/pkg/pathguard"
)

// Edit is one exact replacement: Old occurs once in File (relative to the working directory) and
// is replaced by New.
type Edit struct {
	File, Old, New string
}

// ApplyEdits applies all edits or none; they come from a fix list, so every path also goes
// through RelUntrustedEdit (no .git folder, nothing protected). Edits of one file are applied in order, each to the
// result of the one before. First every edit is checked against the files as they are; only if
// all fit are the files written, each atomically (see rewriteAt). If a write fails, the files
// already written are put back. Files go through the guard like every other edit, and one over
// maxFileBytes is refused.
//
// The returned undo puts every file back to its content before the call, as long as nobody
// changed it since; call it when a later check of the caller fails. It is nil on an error,
// where it was already called.
func ApplyEdits(ctx context.Context, guard *pathguard.Guard, workDir string, edits []Edit, maxFileBytes int64) (undo func() error, err error) {
	var files []string // relative to the workspace root, in order of first use
	originals := map[string][]byte{}
	updated := map[string][]byte{}
	for i, edit := range edits {
		rel, err := guard.RelUntrustedEdit(workDir, edit.File)
		if err != nil {
			return nil, fmt.Errorf("edit %d: %w", i+1, err)
		}
		content, seen := updated[rel]
		if !seen {
			if content, err = readBeneath(guard, rel, maxFileBytes, false); err != nil {
				return nil, fmt.Errorf("edit %d: %w", i+1, err)
			}
			files = append(files, rel)
			originals[rel] = content
		}
		if updated[rel], err = replaceExactlyOnce(content, rel, edit.Old, edit.New); err != nil {
			return nil, fmt.Errorf("edit %d: %w", i+1, err)
		}
	}

	var written []string
	undo = func() error {
		var errs []error
		for i := len(written) - 1; i >= 0; i-- {
			rel := written[i]
			// Not the caller's ctx: undoing must work after a timeout.
			errs = append(errs, rewriteAt(context.Background(), guard, rel, 0, func(content []byte) ([]byte, error) {
				if !bytes.Equal(content, updated[rel]) {
					return nil, errors.New("changed since the edits were applied, so it is not restored")
				}
				return originals[rel], nil
			}))
		}
		written = nil
		return errors.Join(errs...)
	}
	for _, rel := range files {
		err := rewriteAt(ctx, guard, rel, maxFileBytes, func(content []byte) ([]byte, error) {
			if !bytes.Equal(content, originals[rel]) {
				return nil, errors.New("changed since the edits were checked")
			}
			return updated[rel], nil
		})
		var notSynced *syncError
		if err == nil || errors.As(err, &notSynced) {
			written = append(written, rel) // a file whose folder could not be synced was replaced too
		}
		if err != nil {
			return nil, errors.Join(err, undo())
		}
	}
	return undo, nil
}

// ReadFile returns file (relative to workDir), which must be a regular file with a single name
// and at most maxBytes long, read through the guard like an edit is, but without following a
// symlink anywhere on the way, the file itself included. It is for files that come from outside
// (a verdict, a fix list): a link or a second hard link could tie one to a file elsewhere.
func ReadFile(guard *pathguard.Guard, workDir, file string, maxBytes int64) ([]byte, error) {
	rel, err := guard.RelNoSymlinks(workDir, file)
	if err != nil {
		return nil, err
	}
	return readBeneath(guard, rel, maxBytes, true)
}

// readBeneath returns the content of rel, a path relative to the workspace root, which must be
// a regular file of at most maxBytes, with one hard link if singleLink is set.
func readBeneath(guard *pathguard.Guard, rel string, maxBytes int64, singleLink bool) ([]byte, error) {
	dir, file, _, err := openFileBeneath(guard, rel)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	defer file.Close()
	state, err := regularFileState(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	if singleLink && state.links != 1 {
		return nil, fmt.Errorf("%s: has %d hard links; a file from outside must have exactly one name", rel, state.links)
	}
	return readAtMost(file, maxBytes, rel)
}
