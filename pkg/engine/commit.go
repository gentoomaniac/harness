package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// gitRun is one git command of a commit step: its argv without the leading "git", and the
// result.
type gitRun struct {
	argv   []string
	result execx.Result
}

// runCommitStep commits exactly the named files. It runs git itself, outside the policy, which
// denies `add` and `commit` for everybody else (design.md §7):
//
//   - every path goes through pathguard (workspace root, deny list); one that fails is `refused`;
//   - a path is absolute or relative to the working directory; it must be a regular file, or a
//     tracked file that is gone (a deletion); a directory, a symlink or anything else fails
//     the step;
//   - a named file that already has staged changes fails the step: committing it would carry
//     changes someone else staged, and the failure cleanup must only undo what the step added;
//   - git reads the paths literally (GIT_LITERAL_PATHSPECS), so a name like `*` is a file name;
//   - after `git add` the index may change only in the named files, else they are unstaged and
//     the step fails: a commit never carries more than the sheet named.
//
// The author and committer come from [git] author; execx gives git its fixed environment.
func (e *Engine) runCommitStep(ctx context.Context, step runsheet.Step, attempt int) (stepResult, error) {
	description := fmt.Sprintf("git commit -m %q -- %s", step.Message, strings.Join(step.Files, " "))
	files := make([]string, len(step.Files))
	var gone []string // named files that do not exist: allowed only as deletions of tracked files
	for i, file := range step.Files {
		path, err := e.guard.ResolveFrom(e.workDir, file)
		if err != nil {
			return failed(description, ReasonRefused, err.Error()), nil
		}
		files[i] = path
		// path has its symlinks resolved, so a link named as the file would look like its
		// target there: the kind is read from the path as written.
		written := file
		if !filepath.IsAbs(written) {
			written = filepath.Join(e.workDir, written)
		}
		info, err := os.Lstat(written)
		switch {
		case os.IsNotExist(err):
			gone = append(gone, path)
		case err != nil:
			return failed(description, ReasonCommitFailed, err.Error()), nil
		case !info.Mode().IsRegular():
			return failed(description, ReasonCommitFailed, fmt.Sprintf("%s is not a regular file (directories and symlinks are not committed)", file)), nil
		}
	}

	if planted, found := e.repositoryPlanted(); found {
		return failed(description, ReasonRefused, fmt.Sprintf("protected-path violation: a git repository (%s) appeared after the run started, and the harness's git does not use it", planted)), nil
	}
	logPath, err := e.artifactPath(step.ID, attempt, ".log")
	if err != nil {
		return stepResult{}, err
	}
	log, err := rundir.CreateFile(logPath)
	if err != nil {
		return stepResult{}, fmt.Errorf("create log: %w", err)
	}
	defer log.Close()

	env := e.gitEnv()
	git := func(args ...string) (gitRun, error) {
		argv := append([]string{"git"}, args...)
		if err := e.event(rundir.EventCommand, step.ID, attempt, map[string]any{"command": strings.Join(argv, " "), "log": logPath}); err != nil {
			return gitRun{}, err
		}
		run, err := e.runArgv(ctx, argv, step.Timeout.Std(), log, env)
		if err != nil {
			return gitRun{}, err
		}
		err = e.event(rundir.EventCommandEnd, step.ID, attempt, map[string]any{
			"exit": run.ExitCode, "last_line": capout.LastLine(run.Output), "duration_ms": run.Duration.Milliseconds(),
			"timed_out": run.TimedOut,
		})
		return gitRun{argv: args, result: run}, err
	}
	fail := func(run gitRun, detail string) stepResult {
		result := failed(description, ReasonCommitFailed, detail)
		result.Output, result.LogPath = run.result.Output, logPath
		return result
	}
	succeeded := func(run gitRun) bool { return run.result.ExitCode == 0 && !run.result.TimedOut }

	top, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return stepResult{}, err
	}
	if !succeeded(top) {
		return fail(top, "not inside a git repository"), nil
	}
	toplevel := strings.TrimSpace(string(top.result.Output))

	for _, path := range gone {
		tracked, err := git("ls-files", "--error-unmatch", "--", path)
		if err != nil {
			return stepResult{}, err
		}
		if !succeeded(tracked) {
			return fail(tracked, fmt.Sprintf("%s does not exist and is not a tracked file", path)), nil
		}
	}

	preStaged, err := git(append([]string{"diff", "--cached", "--name-only", "--no-renames", "-z", "--"}, files...)...)
	if err != nil {
		return stepResult{}, err
	}
	if !succeeded(preStaged) {
		return fail(preStaged, "git diff --cached failed"), nil
	}
	if names := stagedNames(preStaged.result.Output); len(names) > 0 {
		return fail(preStaged, "named files already have staged changes (unstage them or commit them first): "+strings.Join(names, ", ")), nil
	}

	add, err := git(append([]string{"add", "--"}, files...)...)
	if err != nil {
		return stepResult{}, err
	}
	if !succeeded(add) {
		return fail(add, fmt.Sprintf("git add: exit code %d", add.result.ExitCode)), nil
	}

	// unstage undoes the add, whatever the step then fails on, so a failed commit leaves no
	// staged change of its own behind.
	unstage := func() error {
		_, err := git(append([]string{"reset", "-q", "--"}, files...)...)
		return err
	}
	staged, err := git("diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil {
		return stepResult{}, err
	}
	if !succeeded(staged) {
		return fail(staged, "git diff --cached failed"), unstage()
	}
	if extra := unnamedPaths(toplevel, staged.result.Output, files); len(extra) > 0 {
		return fail(staged, "the index also holds changes to files the step did not name: "+strings.Join(extra, ", ")), unstage()
	}
	if len(bytes.TrimSpace(staged.result.Output)) == 0 {
		return fail(staged, "none of the named files has changes to commit"), nil
	}

	commit, err := git(append([]string{"commit", "-q", "-m", step.Message, "--"}, files...)...)
	if err != nil {
		return stepResult{}, err
	}
	if !succeeded(commit) {
		return fail(commit, fmt.Sprintf("git commit: exit code %d", commit.result.ExitCode)), unstage()
	}
	return stepResult{Command: description, LogPath: logPath}, nil
}

// gitEnv is the environment of the harness's own git commands: paths are literal, and the
// author and committer come from [git] author.
func (e *Engine) gitEnv() []string {
	name, email := e.opts.Config.Git.Identity()
	return []string{
		"GIT_LITERAL_PATHSPECS=1",
		"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email,
	}
}

// stagedNames returns the paths of `git diff --name-only -z` output, relative to the
// repository's top.
func stagedNames(nameOnlyOutput []byte) []string {
	var names []string
	for _, name := range strings.Split(string(nameOnlyOutput), "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// unnamedPaths returns the paths of `git diff --name-only -z` output that are not among files.
func unnamedPaths(toplevel string, nameOnlyOutput []byte, files []string) []string {
	named := map[string]bool{}
	for _, file := range files {
		named[file] = true
	}
	var extra []string
	for _, name := range stagedNames(nameOnlyOutput) {
		if !named[filepath.Join(toplevel, name)] {
			extra = append(extra, name)
		}
	}
	return extra
}
