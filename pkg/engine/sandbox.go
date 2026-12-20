package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/sandbox"
)

// maxKeptOutput is how much of a container command's output the engine keeps in memory (the
// end of it), as execx does for host commands; the full text is in the log file.
const maxKeptOutput = 8 << 20

// stepFailure is an error that fails the step with a reason instead of stopping the run.
type stepFailure struct{ reason, detail string }

func (f *stepFailure) Error() string { return f.reason + ": " + f.detail }

func unavailable(format string, args ...any) *stepFailure {
	return &stepFailure{reason: ReasonSandboxUnavailable, detail: fmt.Sprintf(format, args...)}
}

// stepBox is how one command step runs in a container (design.md §14).
type stepBox struct {
	imageRef, imageID string
	network           string
	devices           []string
	limits            sandbox.Limits
	tmpMax, logMax    int64
}

// sandboxOn reports whether the run's commands run in containers.
func (e *Engine) sandboxOn() bool { return e.opts.Config.Sandbox.Enabled() }

func (e *Engine) sandboxClient() sandbox.Client {
	if e.opts.SandboxRunner != nil {
		return sandbox.Client{Runner: e.opts.SandboxRunner}
	}
	return sandbox.NewClient()
}

// boxedSteps returns the command steps that run in containers: the sheet's, and those of the
// known fixes a triage may apply.
func (e *Engine) boxedSteps() []runsheet.Step {
	var boxed []runsheet.Step
	var visit func(steps []runsheet.Step)
	visit = func(steps []runsheet.Step) {
		for _, step := range steps {
			if step.Kind == runsheet.KindCommand && step.Sandbox != runsheet.SandboxOff {
				boxed = append(boxed, step)
			}
			for _, fixSteps := range step.KnownFixes {
				visit(fixSteps)
			}
		}
	}
	visit(e.opts.Sheet.Steps)
	return boxed
}

// imageRefOf is the image a step's container is made from.
func (e *Engine) imageRefOf(step runsheet.Step) string {
	return cmp.Or(step.Image, e.opts.Config.ImageRef())
}

// startSandbox prepares a new run's containers: it gives the run its owner id, pins every image
// the sheet uses to its id and records the waivers. A missing podman or image is
// sandbox_unavailable: the run does not start.
func (e *Engine) startSandbox(ctx context.Context) error {
	if !e.sandboxOn() {
		return nil
	}
	owner := make([]byte, 6)
	if _, err := rand.Read(owner); err != nil {
		return fmt.Errorf("make the run's owner id: %w", err)
	}
	state := &rundir.SandboxState{Owner: hex.EncodeToString(owner), Images: map[string]string{}}
	client := e.sandboxClient()
	for _, step := range e.boxedSteps() {
		ref := e.imageRefOf(step)
		if _, done := state.Images[ref]; done {
			continue
		}
		id, err := client.ImageID(ctx, ref)
		if err != nil {
			return fmt.Errorf("sandbox_unavailable: image %s: %w (build it with `harness sandbox build`, or set [sandbox] mode = \"off\")", ref, err)
		}
		state.Images[ref] = id
	}
	repository, err := sandbox.FindRepository(e.workDir)
	if err != nil {
		return unavailable("find the git repository: %v", err)
	}
	state.Repository = repository
	e.state.Sandbox = state
	if _, err := e.containerPaths(); err != nil {
		return fmt.Errorf("sandbox_unavailable: %w", err)
	}
	if err := e.event(rundir.EventSandbox, "", 0, map[string]any{"images": state.Images, "owner": state.Owner}); err != nil {
		return err
	}
	for _, step := range e.opts.Sheet.Steps {
		if step.Kind != runsheet.KindCommand {
			continue
		}
		if step.Sandbox == runsheet.SandboxOff {
			if err := e.event(rundir.EventSandboxWaiver, step.ID, 0, map[string]any{"waiver": "sandbox_off"}); err != nil {
				return err
			}
		} else if cmp.Or(step.Network, e.opts.Config.Sandbox.Network) == config.NetworkHost {
			if err := e.event(rundir.EventSandboxWaiver, step.ID, 0, map[string]any{"waiver": "network_host"}); err != nil {
				return err
			}
		}
	}
	return nil
}

// gitPin is the environment that ties the harness's own git to the repository found when the
// run started. Git would otherwise take any `.git` it finds from the working directory up, and
// a command can plant one with a config that names a program to run on the host (a signing
// program, a pager). Without a repository at the start, git is pointed at something that is
// none; the ceiling stops the search for one above the workspace in any case.
func (e *Engine) gitPin() []string {
	repository := e.state.Sandbox.Repository
	gitDir, workTree := cmp.Or(repository.GitDir, "/dev/null"), repository.WorkTree
	pin := []string{"GIT_DIR=" + gitDir, "GIT_CEILING_DIRECTORIES=" + filepath.Dir(e.opts.Config.Workspace.Root)}
	if workTree != "" {
		pin = append(pin, "GIT_WORK_TREE="+workTree)
	}
	return pin
}

// repositoryPlanted reports whether a repository exists that was not there when the run
// started: a command made it, and the harness's own git must not use it.
func (e *Engine) repositoryPlanted() (string, bool) {
	if !e.sandboxOn() || e.state.Sandbox.Repository != (sandbox.Repository{}) {
		return "", false
	}
	found, err := sandbox.FindRepository(e.workDir)
	return found.GitDir, err != nil || found != (sandbox.Repository{})
}

// boxFor returns how a command step runs in a container, nil when it runs on the host.
func (e *Engine) boxFor(step runsheet.Step) (*stepBox, error) {
	if !e.sandboxOn() || step.Sandbox == runsheet.SandboxOff {
		return nil, nil
	}
	cfg := e.opts.Config.Sandbox
	ref := e.imageRefOf(step)
	if e.state.Sandbox == nil || e.state.Sandbox.Images[ref] == "" {
		return nil, unavailable("image %s was not pinned when the run started", ref)
	}
	box := &stepBox{
		imageRef: ref, imageID: e.state.Sandbox.Images[ref],
		network: cmp.Or(step.Network, cfg.Network), devices: slices.Concat(cfg.Devices, step.Devices),
		limits: sandbox.Limits{MemoryBytes: cfg.MemoryMax.Bytes(), Pids: cmp.Or(step.PidsMax, cfg.PidsMax), CPUs: cmp.Or(step.CPUs, cfg.CPUs)},
		tmpMax: cfg.TmpMax.Bytes(), logMax: cfg.LogMax.Bytes(),
	}
	if step.MemoryMax != "" {
		memory, err := sandbox.ParseSize(step.MemoryMax)
		if err != nil {
			return nil, unavailable("memory_max: %v", err)
		}
		box.limits.MemoryBytes = memory
	}
	return box, nil
}

// containerPaths is what the container sees of the workspace: where it is mounted, the paths
// read-only over it, the folders and files hidden. Every path is the resolved one (see
// sandbox.Tree).
type containerPaths struct {
	workspace, workDir                string
	readOnly, hiddenDirs, hiddenFiles []string
}

// containerPaths works out the read-only and hidden paths of the workspace (design.md §14,
// mounts): every .git of the workspace with a worktree's git dir, the pinned repository's, the config, the sheets, the fix lists, the
// containerfile and the [mcp] sheets, those that exist; `harness/` and the deny paths hidden.
// A path of them that is a symlink or lies behind one is refused, as is an extra mount that is
// one or overlaps the workspace; so is a protected or hidden
// file, or one below a protected or hidden folder, with more than one hard link.
func (e *Engine) containerPaths() (containerPaths, error) {
	root := e.opts.Config.Workspace.Root
	tree, err := sandbox.NewTree(root)
	if err != nil {
		return containerPaths{}, err
	}
	for _, mount := range e.opts.Config.Sandbox.Mounts {
		if err := tree.CheckMount(mount); err != nil {
			return containerPaths{}, err
		}
	}
	var readOnly []string
	gitDirs, err := sandbox.FindGitDirs(root, sandbox.MaxGitWalk)
	if err != nil {
		return containerPaths{}, err
	}
	readOnly = append(readOnly, gitDirs...)
	readOnly = append(readOnly, e.state.Sandbox.Repository.Dirs()...)
	readOnly = append(readOnly, e.opts.ConfigPath, e.opts.SheetPath, e.opts.Config.Sandbox.Containerfile)
	for _, step := range e.opts.Sheet.Steps {
		if step.Kind != runsheet.KindApplyFixes {
			continue
		}
		for _, name := range []string{step.Then, step.Fixes} {
			if expanded, err := runsheet.Expand(name, e.vars, nil, false); err == nil && expanded != "" {
				readOnly = append(readOnly, e.absolute(expanded))
			}
		}
	}
	for _, pattern := range e.opts.Config.MCP.Sheets {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			return containerPaths{}, err
		}
		readOnly = append(readOnly, matches...)
	}
	for _, folder := range e.opts.Config.SheetFolders() {
		readOnly = append(readOnly, filepath.Join(root, folder))
	}

	var present, files, folders []string
	for _, path := range readOnly {
		if path == "" {
			continue
		}
		resolved, inside, err := tree.Resolve(path)
		if errors.Is(err, os.ErrNotExist) || (err == nil && !inside) {
			continue
		}
		if err != nil {
			return containerPaths{}, err
		}
		if slices.Contains(present, resolved) {
			continue
		}
		present = append(present, resolved)
		if info, err := os.Stat(resolved); err == nil && info.IsDir() {
			folders = append(folders, resolved)
		} else if err == nil && info.Mode().IsRegular() {
			files = append(files, resolved)
		}
	}
	sort.Strings(present)

	hiddenDirs, hiddenFiles, err := sandbox.ResolveDenied(tree, e.opts.Config.Workspace.Deny)
	if err != nil {
		return containerPaths{}, err
	}
	harness, _, err := tree.Resolve(rundir.HarnessFolder(root))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return containerPaths{}, err
	case !slices.Contains(hiddenDirs, harness):
		hiddenDirs = append(hiddenDirs, harness)
	}
	if err := sandbox.CheckLinks(append(files, hiddenFiles...)); err != nil {
		return containerPaths{}, err
	}
	// Only the pinned repository's objects may be shared by hard link (a clone from a local path).
	var objectStores []string
	for _, dir := range e.state.Sandbox.Repository.Dirs() {
		if store, inside, err := tree.Resolve(filepath.Join(dir, "objects")); err == nil && inside {
			objectStores = append(objectStores, store)
		}
	}
	if err := sandbox.CheckLinksBelow(tree.Real, slices.Concat(folders, hiddenDirs), objectStores, sandbox.MaxLinkWalk); err != nil {
		return containerPaths{}, err
	}
	workDir, _, err := tree.Resolve(e.workDir)
	if err != nil {
		return containerPaths{}, err
	}
	return containerPaths{workspace: tree.Real, workDir: workDir, readOnly: present, hiddenDirs: hiddenDirs, hiddenFiles: hiddenFiles}, nil
}

// lifecycle is the container lifecycle of this run: every phase goes into state.json.
func (e *Engine) lifecycle() sandbox.Lifecycle {
	life := sandbox.Lifecycle{
		Client: e.sandboxClient(),
		Save: func(attempt sandbox.Attempt) error {
			root := e.opts.Config.Workspace.Root
			// The active list is written first, so a crash between the two leaves a container
			// that the list knows about; it is cleared last, once the outcome is saved.
			if attempt.Phase == sandbox.PhaseReleasing {
				if err := rundir.AddActive(root, rundir.ActiveContainer{Run: e.run.ID, ID: attempt.ID}); err != nil {
					return err
				}
			}
			e.state.Sandbox.Container = &attempt
			if err := e.save(); err != nil {
				return err
			}
			if attempt.Phase == sandbox.PhaseEnded {
				return rundir.RemoveActive(root, attempt.ID)
			}
			return nil
		},
		Hook: e.hooks.afterContainerPhase,
	}
	if e.hooks.tuneLifecycle != nil {
		e.hooks.tuneLifecycle(&life)
	}
	return life
}

// abandonLeftover removes the container a crashed attempt left (design.md §14, resume).
func (e *Engine) abandonLeftover(ctx context.Context) error {
	if e.state.Sandbox == nil || e.state.Sandbox.Container == nil {
		return nil
	}
	leftover := *e.state.Sandbox.Container
	note, err := e.lifecycle().Abandon(ctx, leftover)
	if err != nil {
		return unavailable("an earlier attempt of step %s left a container that could not be cleaned up: %v", leftover.StepID, err)
	}
	e.state.Sandbox.Container = nil
	if err := e.save(); err != nil {
		return err
	}
	if leftover.ID != "" {
		if err := rundir.RemoveActive(e.opts.Config.Workspace.Root, leftover.ID); err != nil {
			return err
		}
	}
	return e.event(rundir.EventContainerAbandoned, leftover.StepID, leftover.Attempt, map[string]any{"phase": leftover.Phase, "id": leftover.ID, "note": note})
}

// runInContainer runs argv, which the caller has checked against the policy, in a container
// of its own (one per attempt) and returns what a host run would: exit code, the end of the
// output, whether it timed out, plus the resource limit it hit. The full plain output is in
// logPath. A step failure (stepFailure) is a sandbox that could not do what was asked.
func (e *Engine) runInContainer(ctx context.Context, box *stepBox, stepID string, attempt int, argv []string, timeout time.Duration, logPath string) (execx.Result, error) {
	if err := e.abandonLeftover(ctx); err != nil {
		return execx.Result{}, err
	}
	if _, err := os.Lstat(logPath); err == nil {
		return execx.Result{}, fmt.Errorf("the log %s exists already", logPath)
	}
	paths, err := e.containerPaths()
	if err != nil {
		return execx.Result{}, unavailable("%v", err)
	}
	cfg, owner := e.opts.Config, e.state.Sandbox.Owner
	workspaceSum := sha256.Sum256([]byte(cfg.Workspace.Root))
	name := fmt.Sprintf("harness-%s-%s-%d", owner, stepID, attempt)
	plan := sandbox.Plan{
		Name: name, Owner: owner, WorkspaceHash: hex.EncodeToString(workspaceSum[:8]), ExtraLabels: e.opts.SandboxLabels,
		ImageID: box.imageID, Workspace: paths.workspace, WorkDir: paths.workDir,
		ReadOnly: paths.readOnly, HiddenDirs: paths.hiddenDirs, HiddenFiles: paths.hiddenFiles,
		Mounts: cfg.Sandbox.Mounts, Devices: box.devices, Network: box.network,
		Limits: box.limits, TmpMax: box.tmpMax, LogPath: logPath, Argv: argv,
	}
	createArgs, err := plan.CreateArgs()
	if err != nil {
		return execx.Result{}, unavailable("%v", err)
	}

	result, err := e.lifecycle().Run(ctx, sandbox.Spec{
		Attempt:    sandbox.Attempt{StepID: stepID, Attempt: attempt, Owner: owner, Name: name, Image: box.imageID, LogPath: logPath},
		CreateArgs: createArgs, Limits: box.limits, Timeout: timeout, LogMax: box.logMax,
	})
	if result.Removed {
		e.state.Sandbox.Container = nil
		if saveErr := e.save(); saveErr != nil {
			return execx.Result{}, saveErr
		}
		if result.Attempt.ID != "" {
			if listErr := rundir.RemoveActive(cfg.Workspace.Root, result.Attempt.ID); listErr != nil {
				return execx.Result{}, listErr
			}
		}
	}
	switch {
	case errors.Is(err, sandbox.ErrUnconfirmed):
		return execx.Result{}, &stepFailure{reason: ReasonSandboxUnconfirmed, detail: err.Error()}
	case errors.Is(err, sandbox.ErrUnavailable):
		return execx.Result{}, unavailable("%v", err)
	case err != nil:
		return execx.Result{}, err
	}

	decoded, err := plainLog(logPath, box.logMax)
	if err != nil {
		return execx.Result{}, fmt.Errorf("decode the container's log: %w", err)
	}
	run := execx.Result{ExitCode: result.Outcome.ExitCode, TimedOut: result.TimedOut}
	if !result.Outcome.FinishedAt.IsZero() && result.Outcome.FinishedAt.After(result.Outcome.StartedAt) {
		run.Duration = result.Outcome.FinishedAt.Sub(result.Outcome.StartedAt)
	}
	switch {
	case result.Outcome.OOMKilled:
		run.ResourceLimit = "memory"
	case result.LimitReason != "":
		run.ResourceLimit = result.LimitReason
	}
	if run.ResourceLimit == sandbox.LimitLogMax {
		run.IncompleteWhy = "the log passed log_max (a command still running was stopped)"
	} else if decoded.Incomplete {
		run.IncompleteWhy = "the output is incomplete: " + decoded.Reason
	}
	tail, startsMidLine, err := readTail(logPath, maxKeptOutput)
	if err != nil {
		return execx.Result{}, fmt.Errorf("read the output: %w", err)
	}
	run.Output, run.Truncated, run.TailStartsAtLine = tail, int64(len(tail)) == maxKeptOutput, !startsMidLine

	err = e.event(rundir.EventContainer, stepID, attempt, map[string]any{
		"id": result.Attempt.ID, "image": box.imageID, "exit": run.ExitCode, "oom_killed": result.Outcome.OOMKilled,
		"resource_limit": run.ResourceLimit, "network": box.network,
	})
	return run, err
}

// plainLog rewrites the conmon log at path as the plain text the process wrote (mode 0600). A
// missing log is an empty output.
func plainLog(path string, budget int64) (sandbox.DecodeResult, error) {
	raw, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return sandbox.DecodeResult{}, nil
	}
	if err != nil {
		return sandbox.DecodeResult{}, err
	}
	defer raw.Close()
	plain, err := os.OpenFile(path+".plain", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return sandbox.DecodeResult{}, err
	}
	decoded, err := decodeInto(raw, plain, budget)
	if err != nil {
		os.Remove(plain.Name())
		return sandbox.DecodeResult{}, err
	}
	return decoded, os.Rename(plain.Name(), path)
}

// decodeInto decodes raw into plain and closes plain.
func decodeInto(raw io.Reader, plain *os.File, budget int64) (sandbox.DecodeResult, error) {
	decoded, err := sandbox.DecodeLog(raw, plain, budget)
	return decoded, errors.Join(err, plain.Close())
}
