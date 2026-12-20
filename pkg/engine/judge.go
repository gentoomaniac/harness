package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/expect"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/tools"
)

// The files of a judge round and the words of a verdict, the first line of verdict.md. The
// request is in the round folder (judge/round-<n>/); the verdict and the fix list are read from
// the verdict folder, which is the same unless judge.verdict_dir says otherwise.
const (
	requestFile = "request.md"
	verdictFile = "verdict.md"
	fixesFile   = "fixes.json"

	VerdictApproved        = "APPROVED"
	VerdictChangesRequired = "CHANGES REQUIRED"

	// maxVerdictBytes caps verdict.md: it is a verdict and some reasons, not a report.
	maxVerdictBytes = 64 << 10

	// staleFolder, in a round folder, holds the verdict files that were in the verdict folder
	// when the round's request was published.
	staleFolder = "stale"
)

// judgement is what a judge round decided. fixes is the path of its valid fix list, if it
// asked for changes and gave one.
type judgement struct {
	approved bool
	fixes    string
	// ignoredFixes is set for an approval that came with a fix list.
	ignoredFixes bool
}

// runJudgeStep is the judge kind (design.md §5). A new round builds the packet, which must
// succeed and pass the step's file checks, and numbers a round folder with the request in it.
// Then judge mode `stop` ends the run as escalated, waiting for a verdict in the folder, and
// `call` runs the configured judge command, which writes it. The verdict is read the same way
// in both: a run that waits for it comes back here on resume and only looks for the verdict,
// it does not build the packet again.
//
// A judge step never retries and never stops quietly: handleFailure escalates all of its
// failures.
func (e *Engine) runJudgeStep(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	description := "judge " + step.ID
	if fixes := e.state.PendingFixes; fixes != "" {
		return failed(description, ReasonFixesNotApplied, unappliedFixesMessage(fixes)), nil
	}
	if wait := e.state.JudgeWait; wait != nil && wait.StepID == step.ID {
		if err := e.protectVerdictFiles(wait.VerdictDir); err != nil {
			return stepResult{}, err
		}
		return e.collectVerdict(step, description, wait.VerdictDir, wait.Round, false)
	}
	if e.state.JudgeRound >= e.opts.Config.Limits.JudgeRounds {
		return failed(description, ReasonJudgeRoundsExhausted,
			fmt.Sprintf("%d judge rounds were used and limits.judge_rounds allows no more", e.state.JudgeRound)), nil
	}

	result, err := e.buildPacket(ctx, step, attempt)
	if err != nil || !result.ok() {
		return result, err
	}
	packetPath, err := e.guard.ResolveFrom(e.workDir, step.PacketPath)
	if err != nil {
		return failed(description, ReasonRefused, "packet_path: "+err.Error()), nil
	}
	if _, err := os.Stat(packetPath); err != nil {
		return failed(description, ReasonExpectFailed, "the packet command succeeded but made no "+step.PacketPath), nil
	}

	round := e.state.JudgeRound + 1
	dir := e.run.Path("judge", fmt.Sprintf("round-%d", round))
	if err := e.run.CheckIn("judge", dir); err != nil {
		return stepResult{}, err
	}
	// A crash before the save below leaves this folder behind without the round being counted:
	// the resume numbers the same round again and replaces request.md in the same folder.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return stepResult{}, err
	}
	verdictDir, err := e.verdictDir(round, packetPath, dir)
	if err != nil {
		return failed(description, ReasonRefused, "judge.verdict_dir: "+err.Error()), nil
	}
	if err := os.MkdirAll(verdictDir, 0o700); err != nil {
		return failed(description, ReasonRefused, "judge.verdict_dir: "+err.Error()), nil
	}
	// Stale files go first: protection follows symlinks, so a stale verdict.md that is a link
	// would protect its target instead of the path the new verdict is written to.
	if err := e.moveStaleVerdictAside(dir, verdictDir); err != nil {
		return failed(description, ReasonRefused, "judge.verdict_dir: "+err.Error()), nil
	}
	if err := e.protectVerdictFiles(verdictDir); err != nil {
		return stepResult{}, err
	}
	request, err := e.judgeRequest(step, round, packetPath, verdictDir)
	if err != nil {
		return failed(description, ReasonRefused, err.Error()), nil
	}
	if err := e.writeRoundFile(dir, requestFile, request); err != nil {
		return stepResult{}, err
	}

	// The round counts, and a stopped run waits for it, in one write before the judge is asked.
	called := e.opts.Config.Judge.Mode == config.JudgeModeCall
	e.state.JudgeRound = round
	if !called {
		e.state.JudgeWait = &rundir.JudgeWait{StepID: step.ID, Round: round, Dir: dir, VerdictDir: verdictDir}
	}
	if err := e.save(); err != nil {
		return stepResult{}, err
	}
	if err := e.event(rundir.EventJudgeRound, step.ID, attempt, map[string]any{"round": round, "dir": dir, "mode": e.opts.Config.Judge.Mode}); err != nil {
		return stepResult{}, err
	}
	if !called {
		return awaitingVerdict(description, verdictDir, e.run.ID), nil
	}
	result, err = e.callJudge(ctx, step, attempt, packetPath, verdictDir, round)
	if err != nil || !result.ok() {
		return result, err
	}
	return e.collectVerdict(step, description, verdictDir, round, true)
}

// verdictDir is the folder the verdict of a round is read from: judge.verdict_dir with its
// placeholders filled in and resolved by the guard (inside the workspace, not denied), or the
// round folder.
func (e *Engine) verdictDir(round int, packetPath, roundDir string) (string, error) {
	template := e.opts.Config.Judge.VerdictDir
	if template == "" {
		return roundDir, nil
	}
	fill := strings.NewReplacer(config.PacketPlaceholder, packetPath, config.RoundPlaceholder, strconv.Itoa(round), config.RunPlaceholder, e.run.ID)
	return e.guard.ResolveFrom(e.workDir, fill.Replace(template))
}

// moveStaleVerdictAside moves a verdict.md and fixes.json that are already in the verdict folder
// into judge/round-<n>/stale/ before the request of the round is published: a verdict folder
// that is shared between rounds (judge.verdict_dir without {round}) or left by a crashed
// attempt holds answers to an earlier question, and an answer to this one must be the only
// thing a collect can find. The files are moved by name, never read or followed: a symlink or
// a file with other hard links is moved like any other and keeps its target and its other names.
// A name that is taken in stale/ gets a number.
func (e *Engine) moveStaleVerdictAside(roundDir, verdictDir string) error {
	stale := filepath.Join(roundDir, staleFolder)
	for _, name := range []string{verdictFile, fixesFile} {
		from := filepath.Join(verdictDir, name)
		if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.Mkdir(stale, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if err := e.run.CheckIn(filepath.Join("judge", filepath.Base(roundDir), staleFolder), filepath.Join(stale, name)); err != nil {
			return err
		}
		to := filepath.Join(stale, name)
		for n := 2; ; n++ {
			if _, err := os.Lstat(to); errors.Is(err, fs.ErrNotExist) {
				break
			}
			to = filepath.Join(stale, fmt.Sprintf("%s.%d", name, n))
		}
		if err := os.Rename(from, to); err != nil {
			return fmt.Errorf("move the old %s aside: %w", name, err)
		}
	}
	return nil
}

// protectVerdictFiles keeps fix lists and the model from editing the verdict and fix list of a
// round: a fix must not rewrite the judgement that asked for it.
func (e *Engine) protectVerdictFiles(verdictDir string) error {
	return e.protect(filepath.Join(verdictDir, verdictFile), filepath.Join(verdictDir, fixesFile))
}

// awaitingVerdict is the result of a round that waits for its verdict.
func awaitingVerdict(description, dir, runID string) stepResult {
	return failed(description, ReasonAwaitingVerdict, fmt.Sprintf("waiting for a verdict in %s; then harness resume %s", dir, runID))
}

// buildPacket runs the packet command and the step's file checks. The packet's own `expect`
// decides that the command succeeded; `checks` look into its summary for the lines that must
// be there, since a packet command may print OK although a check inside it failed.
func (e *Engine) buildPacket(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	logPath, err := e.artifactPath(step.ID, attempt, ".log")
	if err != nil {
		return stepResult{}, err
	}
	result, err := e.runChecked(ctx, nil, step.ID, attempt, step.Packet.Command, step.Timeout.Std(), step.Packet.Expect, logPath)
	if err != nil || !result.ok() || len(step.Checks) == 0 {
		return result, err
	}
	checks := expect.Expect{Files: step.Checks}
	if err := checks.Compile(); err != nil {
		return failed(step.Packet.Command, ReasonExpectFailed, err.Error()), nil
	}
	return e.checkExpect(step.ID, attempt, result, checks, expect.Result{}, "")
}

// judgeRequest is request.md: what the judge (a person, a tool or a model) needs to decide,
// and how to hand the decision back.
func (e *Engine) judgeRequest(step runsheet.Step, round int, packetPath, verdictDir string) (string, error) {
	limits := e.opts.Config.Limits
	var b strings.Builder
	fmt.Fprintf(&b, "# Judge request: round %d of run %s\n\n", round, e.run.ID)
	fmt.Fprintf(&b, "- step: %s\n- packet: %s\n- packet command: `%s`\n", step.ID, packetPath, capout.Escape(step.Packet.Command, ""))

	b.WriteString("\n## Summary\n")
	for _, check := range step.Checks {
		path, err := e.guard.ResolveFrom(e.workDir, check.Path)
		if err != nil {
			return "", fmt.Errorf("checks: %s: %w", check.Path, err)
		}
		tail, _, err := readTail(path, int64(limits.OutputBytes))
		if err != nil {
			return "", fmt.Errorf("checks: %s: %w", check.Path, err)
		}
		text, _ := capout.Cap(tail, limits.OutputLines, limits.OutputBytes)
		fmt.Fprintf(&b, "\n%s, all its checks passed; the end of it:\n\n~~~~\n%s~~~~\n", check.Path, withFinalNewline(capout.Escape(text, "\n\t")))
	}

	fmt.Fprintf(&b, `
## What to decide

Is the packet good? Put the decision into %s:

- %s: its first line is %s or %s, then your reasons.
- %s (only with %s): the fix list, steps of kind edit and edit_from_words, see docs/runsheet.md.

Or hand it in with: harness verdict %s pass|fail [--fixes fixes.json]

Then continue the run with: harness resume %s
`, verdictDir, verdictFile, VerdictApproved, VerdictChangesRequired, fixesFile, VerdictChangesRequired, e.run.ID, e.run.ID)
	return b.String(), nil
}

// writeRoundFile writes a file of a judge round folder, checked to lie there.
func (e *Engine) writeRoundFile(dir, name, content string) error {
	path := filepath.Join(dir, name)
	if err := e.run.CheckIn(filepath.Join("judge", filepath.Base(dir)), path); err != nil {
		return err
	}
	return rundir.WriteFileAtomically(path, []byte(content), 0o600)
}

// callJudge runs judge.command for the round: the command line is split into arguments first,
// then the placeholders are replaced inside the arguments, so no value can add arguments.
// The command must be allowed like any other, and has to exit 0; what it decided is read
// from the verdict folder by collectVerdict.
func (e *Engine) callJudge(ctx context.Context, step runsheet.Step, attempt int, packetPath, verdictDir string, round int) (stepResult, error) {
	command := e.opts.Config.Judge.Command
	argv, err := execx.Split(command)
	if err != nil {
		return failed(command, ReasonRefused, err.Error()), nil
	}
	fill := strings.NewReplacer(
		config.PacketPlaceholder, packetPath, config.RoundPlaceholder, strconv.Itoa(round),
		config.RunPlaceholder, e.run.ID, config.VerdictDirPlaceholder, verdictDir)
	for i, arg := range argv {
		argv[i] = fill.Replace(arg)
	}
	cmdline := quoteArgs(argv)
	if err := e.policy.Check(argv); err != nil {
		return failed(cmdline, ReasonRefused, err.Error()), nil
	}
	logPath, err := e.artifactPath(step.ID+"-judge", attempt, ".log")
	if err != nil {
		return stepResult{}, err
	}
	run, err := e.runLogged(ctx, nil, step.ID, attempt, argv, cmdline, step.Timeout.Std(), logPath)
	if err != nil {
		return stepResult{}, err
	}
	result := stepResult{Command: cmdline, Output: run.Output, LogPath: logPath, LastLine: lastLine(logPath, run.Output)}
	switch {
	case run.TimedOut:
		result.Reason, result.Failures = ReasonTimeout, []string{fmt.Sprintf("the judge command timed out after %s", step.Timeout.Std())}
	case run.ExitCode != 0:
		result.Reason, result.Failures = ReasonJudgeFailed, []string{fmt.Sprintf("the judge command exited with code %d", run.ExitCode)}
	}
	return result, nil
}

// quoteArgs shows a command line with each argument in quotes, so an event or an incident
// makes visible where one argument ends: a packet path with a space is still one.
func quoteArgs(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = strconv.Quote(arg)
	}
	return strings.Join(quoted, " ")
}

// collectVerdict reads the verdict of a round and settles it: the round's wait ends, and an
// approval clears the pending fixes, a request for changes with a fix list leaves it for the
// next apply_fixes step, one without ends the step as judge_rejected. A verdict that is
// missing (and awaited, not called) or unusable leaves the wait in place, so a person can
// correct the file and resume again.
func (e *Engine) collectVerdict(step runsheet.Step, description, dir string, round int, called bool) (stepResult, error) {
	requested, err := e.requestTime(round)
	if err != nil {
		return failed(description, ReasonJudgeFailed, err.Error()), nil
	}
	got, err := e.readVerdict(dir, requested)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !called:
		return awaitingVerdict(description, dir, e.run.ID), nil
	case errors.Is(err, fs.ErrNotExist):
		return failed(description, ReasonJudgeFailed, "the judge command wrote no "+verdictFile), nil
	case err != nil:
		return failed(description, ReasonJudgeFailed, err.Error()), nil
	}

	e.state.JudgeWait = nil
	e.state.PendingFixes = got.fixes
	word := VerdictChangesRequired
	if got.approved {
		word = VerdictApproved
	}
	if err := e.event(rundir.EventVerdict, step.ID, 0, map[string]any{"round": round, "verdict": word, "fixes": got.fixes}); err != nil {
		return stepResult{}, err
	}
	if got.ignoredFixes {
		if err := e.event(rundir.EventWarning, step.ID, 0, map[string]any{"message": fmt.Sprintf("round %d: the verdict is %s, so the %s next to it is ignored", round, VerdictApproved, fixesFile)}); err != nil {
			return stepResult{}, err
		}
	}
	if !got.approved && got.fixes == "" {
		return failed(description, ReasonJudgeRejected, fmt.Sprintf("round %d: the judge asked for changes and gave no %s", round, fixesFile)), nil
	}
	return stepResult{Command: fmt.Sprintf("%s: round %d, %s", description, round, word)}, nil
}

// requestTime is when request.md of the round was written: a verdict is only an answer to it
// if it was written later.
func (e *Engine) requestTime(round int) (time.Time, error) {
	sub := filepath.Join("judge", fmt.Sprintf("round-%d", round))
	path := e.run.Path(sub, requestFile)
	if err := e.run.CheckIn(sub, path); err != nil {
		return time.Time{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return time.Time{}, fmt.Errorf("the request of round %d: %w", round, err)
	}
	if !info.Mode().IsRegular() {
		return time.Time{}, fmt.Errorf("%s is not a regular file", path)
	}
	return info.ModTime(), nil
}

// readVerdict reads verdict.md and, for a request for changes, validates fixes.json in the
// verdict folder. Both are untrusted: read through the guard, capped, checked, and no older
// than the request (a verdict that was there before it, or put there with an old modification
// time, answers some other question).
func (e *Engine) readVerdict(dir string, requested time.Time) (judgement, error) {
	text, err := e.readVerdictFile(dir, verdictFile, maxVerdictBytes, requested)
	if err != nil {
		return judgement{}, err
	}
	firstLine, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	switch strings.ToUpper(strings.TrimSpace(firstLine)) {
	case VerdictApproved:
		// An approval takes no fix list; applying one next to it would change what was approved.
		_, fixesErr := e.readVerdictFile(dir, fixesFile, int64(e.opts.Config.Limits.FixBytes), requested)
		return judgement{approved: true, ignoredFixes: !errors.Is(fixesErr, fs.ErrNotExist)}, nil
	case VerdictChangesRequired:
	default:
		return judgement{}, fmt.Errorf("%s must start with %s or %s, it starts with %q", verdictFile, VerdictApproved, VerdictChangesRequired, capout.OneLine(firstLine, 60))
	}

	limits := e.opts.Config.Limits
	fixes, err := e.readVerdictFile(dir, fixesFile, int64(limits.FixBytes), requested)
	if errors.Is(err, fs.ErrNotExist) {
		return judgement{}, nil
	}
	if err != nil {
		return judgement{}, err
	}
	if _, err := runsheet.ParseFixList([]byte(fixes), limits.FixesPerRound); err != nil {
		return judgement{}, fmt.Errorf("%s is not a valid fix list: %w", fixesFile, err)
	}
	return judgement{fixes: filepath.Join(dir, fixesFile)}, nil
}

// readVerdictFile reads a file of the verdict folder through the guard: no symlink on the way,
// a regular file with one name, at most maxBytes, not modified before notBefore. A file that is
// not there gives an error that is fs.ErrNotExist.
func (e *Engine) readVerdictFile(dir, name string, maxBytes int64, notBefore time.Time) (string, error) {
	data, err := tools.ReadFileNotBefore(e.guard, e.workDir, filepath.Join(dir, name), maxBytes, notBefore)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return string(data), nil
}
