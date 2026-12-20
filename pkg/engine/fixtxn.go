package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/tools"
)

// An apply_fixes step changes the project's files and then commits them, and a crash can come
// at any point in between. The step therefore keeps a persistent transaction in
// <run>/fixes/round-<n>/ (design.md §5): txn.json says how far it got, backup/ holds the
// original of every file it may touch. Whatever phase a resume finds, it can put the files
// back and start the step again, or, if the commit was made, go on from it.

// fixPhase is how far a fix transaction got; each value is written to txn.json after the step
// reached it.
type fixPhase string

const (
	// fixApplying: every original is backed up; the files may have been written, partly or all.
	fixApplying fixPhase = "applying"
	// fixApplied: all edits are written (the model's too), each fix step's own verify passed.
	fixApplied fixPhase = "applied"
	// fixVerified: the apply_fixes step's own verify passed.
	fixVerified fixPhase = "verified"
	// fixCommitting: HEAD before the commit is recorded; the commit may or may not exist.
	fixCommitting fixPhase = "committing"
	// fixCommitted: the commit exists (or there was nothing to commit); the step is done.
	fixCommitted fixPhase = "committed"
	// fixRolledBack: every file is back as it was, verified; the step can start again.
	fixRolledBack fixPhase = "rolled_back"
)

const (
	fixTxnFile       = "txn.json"
	fixBackupFolder  = "backup"
	trailerKey       = "Harness-Run"
	gitQueryTimeout  = time.Minute
	defaultFixCommit = "Apply the judge's fixes"
)

// fixTxn is txn.json.
type fixTxn struct {
	StepID string   `json:"step_id"`
	Round  int      `json:"round"`
	Phase  fixPhase `json:"phase"`
	// Steps is the number of steps of the fix list.
	Steps int       `json:"steps"`
	Files []fixFile `json:"files"`
	// Trailer is the line the commit message ends with, so a resume can tell this step's commit
	// from any other: "Harness-Run: <run id> round <n>".
	Trailer string `json:"trailer"`
	// Head is HEAD before the commit; Commit is HEAD after it.
	Head   string `json:"head,omitempty"`
	Commit string `json:"commit,omitempty"`
	// Changed are the files whose content differs from the original: exactly those are staged
	// and committed. It is saved before the commit starts, so a recovery knows what to unstage.
	Changed []string `json:"changed,omitempty"`
}

// fixFile is one file the transaction may touch and its backup.
type fixFile struct {
	// Path is relative to the workspace root.
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
	// SHA256 is the checksum of the original content.
	SHA256 string `json:"sha256"`
	// Backup is the name of the copy in backup/.
	Backup string `json:"backup"`
}

// fixDir is the folder of the transaction of a judge round.
func (e *Engine) fixDir(round int) string {
	return e.run.Path("fixes", fmt.Sprintf("round-%d", round))
}

// loadFixTxn reads txn.json; a folder without one gives nil.
func (e *Engine) loadFixTxn(dir string) (*fixTxn, error) {
	data, err := os.ReadFile(filepath.Join(dir, fixTxnFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var txn fixTxn
	if err := json.Unmarshal(data, &txn); err != nil {
		return nil, err
	}
	return &txn, nil
}

// setFixPhase records that the transaction reached phase, durably, and then lets tests crash
// the run there.
func (e *Engine) setFixPhase(dir string, txn *fixTxn, phase fixPhase) error {
	txn.Phase = phase
	data, err := json.MarshalIndent(txn, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, fixTxnFile)
	if err := e.run.CheckIn(filepath.Join("fixes", filepath.Base(dir)), path); err != nil {
		return err
	}
	if err := rundir.WriteFileAtomically(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", fixTxnFile, err)
	}
	return e.fixStage(string(phase))
}

// fixStage is where tests stop the run as a crash would.
func (e *Engine) fixStage(stage string) error {
	if e.hooks.afterFixStage == nil {
		return nil
	}
	return e.hooks.afterFixStage(stage)
}

// startFixTxn makes the transaction folder anew and copies the original of every file (content
// and mode) into backup/, each fsynced, and fsyncs the folders that hold the new names. No
// txn.json exists before this is done, so a crash in between leaves nothing to recover and the
// step simply starts again.
func (e *Engine) startFixTxn(dir string, txn *fixTxn, rels []string, maxFileBytes int64) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	backups := filepath.Join(dir, fixBackupFolder)
	if err := os.MkdirAll(backups, 0o700); err != nil {
		return err
	}
	// The files are fsynced, but a file is only found after a crash if the names of its folders
	// are too: from the transaction folder up to the run folder.
	for folder := dir; ; folder = filepath.Dir(folder) {
		if err := rundir.SyncDir(folder); err != nil {
			return err
		}
		if e.hooks.afterDirSync != nil {
			e.hooks.afterDirSync(folder)
		}
		if folder == e.run.Dir {
			break
		}
	}
	for i, rel := range rels {
		content, mode, err := tools.ReadWithMode(e.guard, rel, maxFileBytes)
		if err != nil {
			return err
		}
		name := strconv.Itoa(i)
		path := filepath.Join(backups, name)
		if err := e.run.CheckIn(filepath.Join("fixes", filepath.Base(dir), fixBackupFolder), path); err != nil {
			return err
		}
		if err := rundir.WriteFileAtomically(path, content, 0o600); err != nil {
			return fmt.Errorf("back up %s: %w", rel, err)
		}
		txn.Files = append(txn.Files, fixFile{Path: rel, Mode: uint32(mode), SHA256: checksum(content), Backup: name})
	}
	return nil
}

func checksum(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// restoreFixFiles puts every file of the transaction back from its backup, whether or not it
// was written, and reads each one again to check content and mode. It goes on after a failure
// so as much as possible is restored, and returns all of them.
func (e *Engine) restoreFixFiles(dir string, txn *fixTxn, maxFileBytes int64) error {
	var errs []error
	for _, file := range txn.Files {
		err := func() error {
			content, err := os.ReadFile(filepath.Join(dir, fixBackupFolder, file.Backup))
			if err != nil {
				return err
			}
			if checksum(content) != file.SHA256 {
				return errors.New("the backup does not match its checksum")
			}
			if err := tools.WriteBack(e.guard, file.Path, content, os.FileMode(file.Mode)); err != nil {
				return err
			}
			restored, mode, err := tools.ReadWithMode(e.guard, file.Path, maxFileBytes)
			if err != nil {
				return err
			}
			if !bytes.Equal(restored, content) || uint32(mode) != file.Mode {
				return errors.New("after the restore the file is not as it was")
			}
			return nil
		}()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file.Path, err))
		}
	}
	return errors.Join(errs...)
}

// gitHead is the commit HEAD points to, or "" in a repository without a commit.
func (e *Engine) gitHead(ctx context.Context) (string, error) {
	run, err := e.runArgv(ctx, []string{"git", "rev-parse", "--verify", "-q", "HEAD"}, gitQueryTimeout, nil, e.gitEnv())
	if err != nil {
		return "", err
	}
	if run.TimedOut {
		return "", errors.New("git rev-parse HEAD timed out")
	}
	if run.ExitCode != 0 {
		return "", nil
	}
	return strings.TrimSpace(string(run.Output)), nil
}

// findFixCommit looks for the commit of the transaction, whose message has its trailer as a
// line of its own, in the history made since HEAD was recorded (txn.Head..HEAD). It is not
// enough to look at HEAD: a hook, a person or another tool may have committed after it. The
// result is the commit's id; "" with no error means HEAD did not move, so the commit was not
// made. An error means the answer is not safe to guess: git failed, or HEAD moved and none of
// the new history is the transaction's (somebody committed, reset or rebased).
func (e *Engine) findFixCommit(ctx context.Context, txn *fixTxn) (string, error) {
	head, err := e.gitHead(ctx)
	if err != nil {
		return "", err
	}
	if head == txn.Head {
		return "", nil
	}
	history := "HEAD"
	if txn.Head != "" {
		history = txn.Head + "..HEAD"
	}
	candidates, err := e.gitOutput(ctx, "log", "--format=%H", "--fixed-strings", "--grep="+txn.Trailer, history, "--")
	if err != nil {
		return "", err
	}
	for _, commit := range strings.Fields(candidates) {
		message, err := e.gitOutput(ctx, "log", "-1", "--format=%B", commit, "--")
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(message, "\n") {
			if strings.TrimSpace(line) == txn.Trailer {
				return commit, nil
			}
		}
	}
	return "", fmt.Errorf("HEAD moved from %q to %q and no commit in between carries the trailer %q: the history is ambiguous", txn.Head, head, txn.Trailer)
}

// gitOutput runs git with args and returns what it printed.
func (e *Engine) gitOutput(ctx context.Context, args ...string) (string, error) {
	run, err := e.runArgv(ctx, append([]string{"git"}, args...), gitQueryTimeout, nil, e.gitEnv())
	if err != nil {
		return "", err
	}
	if run.TimedOut || run.ExitCode != 0 {
		return "", fmt.Errorf("git %s failed (exit code %d, timed out %v)", args[0], run.ExitCode, run.TimedOut)
	}
	return string(run.Output), nil
}

// stagedFixFiles returns the files of rels (relative to the workspace root) that have staged
// changes. The index is shared with the person using the repository: the transaction takes
// only files nobody staged anything for, so what it stages later is all its own.
func (e *Engine) stagedFixFiles(ctx context.Context, rels []string) ([]string, error) {
	argv := []string{"git", "diff", "--cached", "--name-only", "--no-renames", "-z", "--"}
	for _, rel := range rels {
		argv = append(argv, filepath.Join(e.opts.Config.Workspace.Root, rel))
	}
	run, err := e.runArgv(ctx, argv, gitQueryTimeout, nil, e.gitEnv())
	if err != nil {
		return nil, err
	}
	if run.TimedOut || run.ExitCode != 0 {
		return nil, fmt.Errorf("git diff --cached exited with code %d", run.ExitCode)
	}
	return stagedNames(run.Output), nil
}

// unstageFixFiles drops what an interrupted commit left in the index. The commit stages exactly
// txn.Changed, which is saved before the commit starts, and the transaction only took files
// without staged changes: those paths are its own to unstage, and no others.
func (e *Engine) unstageFixFiles(ctx context.Context, txn *fixTxn) error {
	argv := []string{"git", "reset", "-q", "--"}
	for _, rel := range txn.Changed {
		argv = append(argv, filepath.Join(e.opts.Config.Workspace.Root, rel))
	}
	run, err := e.runArgv(ctx, argv, gitQueryTimeout, nil, e.gitEnv())
	if err != nil {
		return err
	}
	if run.TimedOut || run.ExitCode != 0 {
		return fmt.Errorf("git reset exited with code %d", run.ExitCode)
	}
	return nil
}
