package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/gentoomaniac/harness/pkg/engine"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// VerdictArgs are the flags and arguments of `harness verdict`.
type VerdictArgs struct {
	RunID string
	// Round is the judge round the verdict is for; 0 does not check it. Given, it must be the
	// round the run waits for.
	Round int
	// Approved is the verdict: pass (true) or fail (false).
	Approved bool
	// Fixes is the path of a fixes.json that goes with a fail; "-" reads standard input.
	Fixes string
	// Reason is written under the verdict word in verdict.md.
	Reason string
	// Config is --config; empty means look for harness.toml.
	Config string
}

// Verdict is `harness verdict`: it hands in the verdict for the judge round a run waits for,
// the same as writing verdict.md and fixes.json into the verdict folder (judge.verdict_dir) by hand, but checked
// first. It does not resume the run.
func (e Env) Verdict(args VerdictArgs) error {
	cfg, err := e.loadConfig(args.Config, "")
	if err != nil {
		return err
	}
	run, err := rundir.Open(cfg.Workspace.Root, cfg.Workspace.Deny, args.RunID)
	if err != nil {
		return err
	}
	var fixes []byte
	if args.Fixes != "" {
		if fixes, err = readFixes(args.Fixes, cfg.Limits.FixBytes); err != nil {
			return err
		}
	}
	dir, err := engine.SubmitVerdict(run, cfg, args.Round, args.Approved, args.Reason, fixes)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "verdict written to %s\ncontinue the run with: harness resume %s\n", dir, run.ID)
	return nil
}

// readFixes reads a fix list from a file, or standard input for "-", at most maxBytes: a longer
// one is an error, not a cut-off list.
func readFixes(path string, maxBytes int) ([]byte, error) {
	var source io.Reader = os.Stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		source = file
	}
	data, err := io.ReadAll(io.LimitReader(source, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, errors.New("the fix list is over limits.fix_bytes")
	}
	return data, nil
}
