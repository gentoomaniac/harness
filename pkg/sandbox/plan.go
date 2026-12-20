package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// The labels of every container the harness creates. A label only narrows a listing; the
// recorded id is what authorizes an action (design.md §14, ownership).
const (
	LabelOwner     = "harness.owner"
	LabelWorkspace = "harness.workspace"
)

// Plan is everything one container needs besides its image's contents: what it mounts, hides,
// limits and runs. CreateArgs turns it into the argv of `podman create`.
type Plan struct {
	// Name, Owner and WorkspaceHash identify the container; ExtraLabels are more `key=value`
	// labels (tests add harness.test=1).
	Name, Owner, WorkspaceHash string
	ExtraLabels                []string
	// ImageID is the pinned image id the container is created from, never a tag.
	ImageID string
	// Workspace is mounted read-write at the same path; WorkDir is the working directory.
	Workspace, WorkDir string
	// ReadOnly paths (files or folders) are bound read-only over the workspace; HiddenDirs get an
	// empty read-only tmpfs and HiddenFiles /dev/null over them. All lie inside Workspace.
	ReadOnly, HiddenDirs, HiddenFiles []string
	// Mounts are extra host paths bound read-only at the same path.
	Mounts  []string
	Devices []string
	// Network is none, pasta or host.
	Network string
	Limits  Limits
	// TmpMax is the size in bytes of the container's own /tmp.
	TmpMax  int64
	LogPath string
	// Argv is the command, run without a shell.
	Argv []string
}

// containerHome is where HOME, XDG_CACHE_HOME and TMPDIR point: the private tmpfs, since
// `--userns keep-id` would otherwise name a home that does not exist on a read-only root.
const containerHome = "/tmp"

// CreateArgs returns the arguments of `podman create` (design.md §14, flags).
func (p Plan) CreateArgs() ([]string, error) {
	args := []string{
		"--pull", "never", "--name", p.Name,
		"--label", LabelOwner + "=" + p.Owner, "--label", LabelWorkspace + "=" + p.WorkspaceHash,
	}
	for _, label := range p.ExtraLabels {
		args = append(args, "--label", label)
	}
	args = append(args,
		"--init", "--userns", "keep-id", "--cap-drop", "all", "--security-opt", "no-new-privileges",
		"--read-only", "--tmpfs", "/run",
		// exec: build tools run what they build in /tmp; the workspace is executable anyway.
		"--tmpfs", "/tmp:rw,exec,mode=1777,size="+strconv.FormatInt(p.TmpMax, 10),
		"--memory", strconv.FormatInt(p.Limits.MemoryBytes, 10), "--memory-swap", strconv.FormatInt(p.Limits.MemoryBytes, 10),
		"--pids-limit", strconv.Itoa(p.Limits.Pids), "--cpus", strconv.FormatFloat(p.Limits.CPUs, 'f', -1, 64),
		"--network", p.Network,
		"--env", "HOME="+containerHome, "--env", "XDG_CACHE_HOME="+containerHome, "--env", "TMPDIR="+containerHome,
		"--log-driver", "k8s-file", "--log-opt", "path="+p.LogPath,
		"--workdir", p.WorkDir,
	)
	if len(p.Devices) > 0 {
		args = append(args, "--group-add", "keep-groups")
		for _, device := range p.Devices {
			args = append(args, "--device", device)
		}
	}

	// Mount arguments: the workspace first; podman orders mounts by depth, so the ones below it
	// land on top whatever the order here.
	mounts := []string{"type=bind,source=" + p.Workspace + ",destination=" + p.Workspace}
	for _, path := range slices.Concat(p.ReadOnly, p.Mounts) {
		mounts = append(mounts, "type=bind,source="+path+",destination="+path+",ro=true")
	}
	for _, path := range p.HiddenDirs {
		mounts = append(mounts, "type=tmpfs,destination="+path+",ro=true,tmpfs-size=4k,notmpcopyup")
	}
	for _, path := range p.HiddenFiles {
		mounts = append(mounts, "type=bind,source=/dev/null,destination="+path+",ro=true")
	}
	for _, mount := range mounts {
		args = append(args, "--mount", mount)
	}
	for _, path := range slices.Concat([]string{p.Workspace, p.WorkDir}, p.ReadOnly, p.Mounts, p.HiddenDirs, p.HiddenFiles, p.Devices) {
		if strings.ContainsAny(path, ",\"\n") {
			return nil, fmt.Errorf("the path %q has a comma, a quote or a newline, which podman's --mount syntax cannot carry", path)
		}
	}
	return append(append(args, p.ImageID), p.Argv...), nil
}

// ResolveDenied expands deny entries (globs allowed) and returns the existing matches that lie
// inside root, split into folders and files. Paths outside the workspace are not visible in
// the container anyway.
func ResolveDenied(root string, deny []string) (dirs, files []string, err error) {
	for _, entry := range deny {
		matches, err := filepath.Glob(entry)
		if err != nil {
			return nil, nil, fmt.Errorf("deny entry %q: %w", entry, err)
		}
		for _, match := range matches {
			if !Within(root, match) {
				continue
			}
			info, err := os.Stat(match)
			if err != nil {
				continue
			}
			if info.IsDir() {
				dirs = append(dirs, match)
			} else {
				files = append(files, match)
			}
		}
	}
	return dirs, files, nil
}

// Within reports whether path is root or lies below it (lexically): only such paths are
// visible in the container, so only they need hiding or a read-only mount.
func Within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

// CheckLinks refuses a regular file with more than one hard link: a link elsewhere in the
// writable workspace would be a writable alias of a protected or hidden file.
func CheckLinks(files []string) error {
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 {
			return fmt.Errorf("%s has %d hard links; a link elsewhere in the workspace would stay writable inside the container. Remove the extra links", path, stat.Nlink)
		}
	}
	return nil
}

// GitDirs returns the folders `.git` of a workspace needs read-only: `.git` itself, and for a
// `.git` file (a worktree or submodule) the git dir it names and that one's common dir.
func GitDirs(workspace string) ([]string, error) {
	dotGit := filepath.Join(workspace, ".git")
	info, err := os.Lstat(dotGit)
	switch {
	case os.IsNotExist(err):
		return nil, nil
	case err != nil:
		return nil, err
	case info.IsDir():
		return []string{dotGit}, nil
	}
	content, err := os.ReadFile(dotGit)
	if err != nil {
		return nil, err
	}
	target, found := strings.CutPrefix(strings.TrimSpace(string(content)), "gitdir:")
	if !found {
		return nil, fmt.Errorf("%s is neither a folder nor a gitdir file", dotGit)
	}
	gitDir := strings.TrimSpace(target)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(workspace, gitDir)
	}
	dirs := []string{dotGit, filepath.Clean(gitDir)}
	if common, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		commonDir := strings.TrimSpace(string(common))
		if !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(gitDir, commonDir)
		}
		dirs = append(dirs, filepath.Clean(commonDir))
	}
	return dirs, nil
}
