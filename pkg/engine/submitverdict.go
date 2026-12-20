package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/pathguard"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// SubmitVerdict hands in the verdict for the judge round a run waits for (judge mode stop): it
// writes verdict.md, and fixes.json when the verdict asks for changes and brings a fix list,
// into the verdict folder of the round (judge.verdict_dir), and returns the folder. It does not
// resume the run. The fix list is checked first, so a bad one is refused now, not when the run
// reads it. The run must not be driven by a process: the run lock is taken, like by a resume.
// round is the judge round the verdict is for (the number status and request.md show); it is
// compared under the lock with the round the run waits for, so a verdict made for an earlier
// round cannot answer a later one. Zero means the round is not checked (the owner's CLI).
//
// fixes.json goes in first and verdict.md last, so whoever sees a verdict sees its fix list.
func SubmitVerdict(run *rundir.Run, cfg *config.Config, round int, approved bool, reasons string, fixes []byte) (dir string, err error) {
	if err := run.Lock(); err != nil {
		return "", err
	}
	defer run.Unlock()
	state, err := run.LoadState()
	if err != nil {
		return "", err
	}
	wait := state.JudgeWait
	if wait == nil {
		return "", fmt.Errorf("run %s does not wait for a verdict", run.ID)
	}
	if round != 0 && round != wait.Round {
		return "", fmt.Errorf("run %s waits for the verdict of judge round %d, not round %d; read the request.md of round %d", run.ID, wait.Round, round, wait.Round)
	}
	limits := cfg.Limits
	if approved && len(fixes) > 0 {
		return "", errors.New("an approved verdict takes no fix list")
	}
	if len(fixes) > limits.FixBytes {
		return "", fmt.Errorf("the fix list is %d bytes, over the limit of %d", len(fixes), limits.FixBytes)
	}
	if len(fixes) > 0 {
		if _, err := runsheet.ParseFixList(fixes, limits.FixesPerRound); err != nil {
			return "", fmt.Errorf("not a valid fix list: %w", err)
		}
	}

	// The folder is where the engine will read from: inside the workspace, no link on the way.
	guard, err := pathguard.New(cfg.Workspace.Root, cfg.Workspace.Deny)
	if err != nil {
		return "", err
	}
	defer guard.Close()
	fixesPath, verdictPath := filepath.Join(wait.VerdictDir, fixesFile), filepath.Join(wait.VerdictDir, verdictFile)
	for _, path := range []string{fixesPath, verdictPath} {
		if _, err := guard.RelNoSymlinks(cfg.Workspace.WorkDir(), path); err != nil {
			return "", err
		}
	}
	if len(fixes) > 0 {
		err = rundir.WriteFileAtomically(fixesPath, fixes, 0o600)
	} else if rmErr := os.Remove(fixesPath); !errors.Is(rmErr, os.ErrNotExist) {
		err = rmErr // an older fix list must not go with this verdict
	}
	if err != nil {
		return "", err
	}
	word := VerdictChangesRequired
	if approved {
		word = VerdictApproved
	}
	text := word + "\n"
	if reasons != "" {
		text += "\n" + reasons + "\n"
	}
	return wait.VerdictDir, rundir.WriteFileAtomically(verdictPath, []byte(text), 0o600)
}
