package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/gentoomaniac/harness/images"
	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/sandbox"
)

// baseImageRepo is the repository `harness sandbox build` gives the shipped base image.
const baseImageRepo = "localhost/harness-base"

// SandboxArgs are the arguments of the `harness sandbox` commands.
type SandboxArgs struct {
	// Config is the config file; empty means the usual places.
	Config string
	// Sheet, for check: the run sheet whose steps are summarised.
	Sheet string
	// Base, for build: build the shipped base image even when the config names a containerfile.
	Base bool
}

func (e Env) sandboxClient() sandbox.Client {
	if e.SandboxRunner != nil {
		return sandbox.Client{Runner: e.SandboxRunner}
	}
	return sandbox.NewClient()
}

// SandboxCheck is `harness sandbox check`: what podman and the host offer, what the config asks
// for, and what each step of a sheet would get. It returns 1 when the sandbox could not run
// as configured here.
func (e Env) SandboxCheck(ctx context.Context, args SandboxArgs) (int, error) {
	cfg, err := e.loadConfig(args.Config, args.Sheet)
	if err != nil {
		return 0, err
	}
	problems := 0
	report := func(ok bool, format string, values ...any) {
		mark := "ok  "
		if !ok {
			mark, problems = "FAIL", problems+1
		}
		fmt.Fprintf(e.Stdout, "%s %s\n", mark, fmt.Sprintf(format, values...))
	}

	client := e.sandboxClient()
	info, err := client.Info(ctx)
	if err != nil {
		report(false, "podman: %v", err)
		fmt.Fprintln(e.Stdout, "     install rootless podman (and pasta for network = \"pasta\"); the harness never installs software")
		return 1, nil
	}
	report(true, "podman %s", info.Version)
	report(info.Rootless, "rootless: %v", info.Rootless)
	report(info.CgroupVersion == "v2", "cgroup %s", info.CgroupVersion)
	missing := slices.DeleteFunc([]string{"cpu", "memory", "pids"}, func(controller string) bool { return slices.Contains(info.Controllers, controller) })
	report(len(missing) == 0, "cgroup controllers delegated to you: %s%s", strings.Join(info.Controllers, " "), missingNote(missing))
	fmt.Fprintf(e.Stdout, "     pasta: %s\n", orNone(info.PastaExecutable))

	fmt.Fprintf(e.Stdout, "sandbox mode: %s (backend %s)\n", cfg.Sandbox.Mode, cfg.Sandbox.Backend)
	var steps []runsheet.Step
	if args.Sheet != "" {
		sheet, err := runsheet.Load(args.Sheet, nil)
		if err != nil {
			return 0, err
		}
		steps = sheet.Steps
	}
	refs := []string{cfg.ImageRef()}
	for _, step := range steps {
		if step.Kind == runsheet.KindCommand && step.Image != "" && !slices.Contains(refs, step.Image) {
			refs = append(refs, step.Image)
		}
	}
	for _, ref := range refs {
		id, err := client.ImageID(ctx, ref)
		if err != nil {
			report(false, "image %s: not found; run `harness sandbox build`", ref)
			continue
		}
		report(true, "image %s: %s", ref, id)
	}
	if cfg.Sandbox.Network == config.NetworkPasta && info.PastaExecutable == "" {
		report(false, "network = \"pasta\" needs pasta, and podman found none")
	}

	if len(steps) > 0 {
		e.printStepSummary(cfg, steps)
	}
	if problems > 0 {
		return 1, nil
	}
	return 0, nil
}

func missingNote(missing []string) string {
	if len(missing) == 0 {
		return ""
	}
	return " (missing: " + strings.Join(missing, " ") + "; see the docs on delegating cgroup controllers)"
}

func orNone(text string) string {
	if text == "" {
		return "not found"
	}
	return text
}

// printStepSummary says where each step of the sheet would run and with what.
func (e Env) printStepSummary(cfg *config.Config, steps []runsheet.Step) {
	table := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "STEP\tKIND\tRUNS\tIMAGE\tNETWORK\tMEMORY\tPIDS\tCPUS")
	for _, step := range steps {
		where, image, network, memory, pids, cpus := "host", "", "", "", "", ""
		switch {
		case step.Kind != runsheet.KindCommand:
			where = "host (not a command step)"
		case step.Sandbox == runsheet.SandboxOff:
			where = "host (sandbox: off)"
		case !cfg.Sandbox.Enabled():
			where = "host (mode off)"
		default:
			where = "container"
			image = cmp.Or(step.Image, cfg.ImageRef())
			network = cmp.Or(step.Network, cfg.Sandbox.Network)
			memory = cmp.Or(step.MemoryMax, fmt.Sprintf("%dM", cfg.Sandbox.MemoryMax.Bytes()>>20))
			pids = fmt.Sprint(cmp.Or(step.PidsMax, cfg.Sandbox.PidsMax))
			cpus = fmt.Sprint(cmp.Or(step.CPUs, cfg.Sandbox.CPUs))
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", step.ID, step.Kind, where, image, network, memory, pids, cpus)
	}
	_ = table.Flush()
}

// SandboxBuild is `harness sandbox build`: it builds the project's containerfile (when the
// config names one) or the base image shipped with the harness, and tags it
// `<repo>:<content hash>` and `<repo>:latest`. This is the one command that may download:
// the Containerfile's FROM image and packages. A run never builds or pulls.
func (e Env) SandboxBuild(ctx context.Context, args SandboxArgs) (int, error) {
	repo, content, path := baseImageRepo, images.BaseContainerfile, ""
	cfg, err := e.loadConfig(args.Config, "")
	switch {
	case err != nil && !errors.Is(err, errNoConfig):
		return 0, err
	case err == nil && cfg.Sandbox.Containerfile != "" && !args.Base:
		repo = sandbox.ProjectImageRepo(cfg.Workspace.Root)
		path = cfg.Sandbox.Containerfile
		if content, err = os.ReadFile(path); err != nil {
			return 0, err
		}
	}

	contextDir := ""
	if path == "" {
		// The shipped file is written to a folder of its own under the user's cache, so the
		// build never reads a project folder.
		cache, err := os.UserCacheDir()
		if err != nil {
			return 0, err
		}
		buildRoot := filepath.Join(cache, "harness", "build")
		if err := os.MkdirAll(buildRoot, 0o755); err != nil {
			return 0, err
		}
		if contextDir, err = os.MkdirTemp(buildRoot, "base"); err != nil {
			return 0, err
		}
		defer os.RemoveAll(contextDir)
		path = filepath.Join(contextDir, "Containerfile")
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return 0, err
		}
	} else {
		contextDir = filepath.Dir(path)
	}

	fmt.Fprintf(e.Stdout, "building %s:%s from %s (this may download images and packages)\n", repo, sandbox.ContentTag(content), path)
	printed, err := e.sandboxClient().Build(ctx, repo, path, contextDir, content)
	fmt.Fprintln(e.Stdout, printed)
	if err != nil {
		return 1, err
	}
	fmt.Fprintf(e.Stdout, "tagged %s:%s and %s:latest\n", repo, sandbox.ContentTag(content), repo)
	return 0, nil
}

// SandboxClean is `harness sandbox clean`: it removes the containers that runs of this
// workspace left behind (a crash, a failed removal), by the ids their state.json recorded, for
// runs nobody drives right now. Nothing else is touched, whatever its labels say.
func (e Env) SandboxClean(ctx context.Context, args SandboxArgs) (int, error) {
	root, deny, err := e.workspace(args.Config)
	if err != nil {
		return 0, err
	}
	ids, err := rundir.List(root)
	if err != nil {
		return 0, err
	}
	lock, err := rundir.LockWorkspace(root, 0)
	if err != nil {
		return 0, err
	}
	defer lock.Unlock()
	life := sandbox.Lifecycle{Client: e.sandboxClient()}
	removed, failed := 0, 0
	for _, id := range ids {
		run, err := rundir.Open(root, deny, id)
		if err != nil {
			return 0, err
		}
		if !run.HasState() {
			continue
		}
		if err := run.Lock(); err != nil {
			fmt.Fprintf(e.Stdout, "run %s: in use, skipped\n", id)
			continue
		}
		cleaned, err := cleanRun(ctx, life, run, root)
		run.Unlock()
		switch {
		case err != nil:
			failed++
			fmt.Fprintf(e.Stdout, "run %s: %v\n", id, err)
		case cleaned != "":
			removed++
			fmt.Fprintf(e.Stdout, "run %s: %s\n", id, cleaned)
		}
	}
	fmt.Fprintf(e.Stdout, "%d container(s) cleaned up, %d failed\n", removed, failed)
	if failed > 0 {
		return 1, nil
	}
	return 0, nil
}

// cleanRun removes the container a run's state records, if any, and clears the record. The run
// must be locked by the caller.
func cleanRun(ctx context.Context, life sandbox.Lifecycle, run *rundir.Run, root string) (string, error) {
	state, err := run.LoadState()
	if err != nil {
		return "", err
	}
	if state.Sandbox == nil || state.Sandbox.Container == nil {
		return "", nil
	}
	attempt := *state.Sandbox.Container
	note, err := life.Abandon(ctx, attempt)
	if err != nil {
		return "", err
	}
	state.Sandbox.Container = nil
	if err := run.SaveState(state); err != nil {
		return "", err
	}
	if attempt.ID != "" {
		if err := rundir.RemoveActive(root, attempt.ID); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("container %s of step %s: %s", shortID(attempt.ID), attempt.StepID, note), nil
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
