package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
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
	// The entrypoint is cleared so Argv runs as given whatever the image declares; the proxy
	// variables of the host (which may carry credentials) are not copied into the container.
	args = append(args,
		"--entrypoint", "", "--http-proxy=false",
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

// Tree is a workspace as the container sees it: its root as configured and the same folder with
// every symlink resolved. Podman follows a symlink used as a bind source, so a path the
// container writes to (the workspace is writable) must never reach a mount through one.
type Tree struct{ Root, Real string }

// NewTree resolves the symlinks of root, which must exist.
func NewTree(root string) (Tree, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return Tree{}, fmt.Errorf("resolve the workspace %s: %w", root, err)
	}
	return Tree{Root: root, Real: real}, nil
}

// Resolve returns the path to mount or hide for a path of the workspace, in the form of the real
// root. A missing path is os.ErrNotExist and a path outside the workspace is not inside (neither
// is visible in the container). A path with a symlink in it, as one that reaches the workspace
// through a link, is an error: the container could be made to mount what the link points to.
func (t Tree) Resolve(path string) (resolved string, inside bool, err error) {
	var rel string
	for _, base := range []string{t.Root, t.Real} {
		if Within(base, path) {
			rel, _ = filepath.Rel(base, path)
			inside = true
			break
		}
	}
	if !inside {
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", false, nil // not there, or not ours to look at
		}
		if Within(t.Real, target) {
			return "", false, fmt.Errorf("%s reaches the workspace through a symlink (it is %s); name the real path", path, target)
		}
		return "", false, nil
	}
	resolved = filepath.Join(t.Real, rel)
	target, err := filepath.EvalSymlinks(resolved)
	if err != nil {
		return "", true, err
	}
	if target != resolved {
		return "", true, fmt.Errorf("%s is or lies behind a symlink (it resolves to %s); a symlink could make the container mount something else", path, target)
	}
	return resolved, true, nil
}

// CheckMount refuses an extra mount (`[sandbox] mounts`) that is or lies behind a symlink, or
// that overlaps the workspace in either form of its path: mounted read-only at its own path
// over or around the workspace it would hide part of it or carry what lies around it (and the
// workspace's own protections) into the container. A link could point the mount anywhere.
func (t Tree) CheckMount(path string) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("mount %s: %w", path, err)
	}
	if target != filepath.Clean(path) {
		return fmt.Errorf("mount %s is or lies behind a symlink (it resolves to %s); name the real path", path, target)
	}
	for _, workspace := range []string{t.Root, t.Real} {
		if Within(workspace, target) || Within(target, workspace) {
			return fmt.Errorf("mount %s is inside the workspace %s or contains it", path, workspace)
		}
	}
	return nil
}

// ResolveDenied expands deny entries (globs allowed) and returns the existing matches that lie
// inside the workspace, split into folders and files, as Resolve names them. Paths outside the
// workspace are not visible in the container anyway; a match behind a symlink is an error.
func ResolveDenied(tree Tree, deny []string) (dirs, files []string, err error) {
	for _, entry := range deny {
		matches, err := filepath.Glob(entry)
		if err != nil {
			return nil, nil, fmt.Errorf("deny entry %q: %w", entry, err)
		}
		for _, match := range matches {
			resolved, inside, err := tree.Resolve(match)
			if errors.Is(err, os.ErrNotExist) || (err == nil && !inside) {
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("deny entry %q: %w", entry, err)
			}
			info, err := os.Stat(resolved)
			if err != nil {
				continue
			}
			switch {
			case slices.Contains(dirs, resolved) || slices.Contains(files, resolved):
			case info.IsDir():
				dirs = append(dirs, resolved)
			default:
				files = append(files, resolved)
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

// MaxLinkWalk is how many entries CheckLinksBelow looks at before it gives up.
const MaxLinkWalk = 200_000

// CheckLinksBelow is CheckLinks for every regular file below the folders, which are protected or
// hidden: a hard link to one of their files, made earlier in the writable part of the workspace,
// would be a writable alias of it. The walk does not follow symlinks and stops with an error
// past limit entries: a tree too big to check is not one to trust.
//
// A file without write bits below one of the objectStores is let through while every name of its
// inode lies below the objectStores: git stores objects read-only and shares them between the
// repositories of a local clone. An object with a name anywhere else is refused (the container's
// user owns the file, so it could chmod that name and overwrite the shared inode); workspace is
// searched for that name only to say where it is.
func CheckLinksBelow(workspace string, folders, objectStores []string, limit int) error {
	type object struct {
		links uint64
		names map[string]bool
	}
	objects := map[[2]uint64]*object{}
	seen := 0
	for _, folder := range folders {
		err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if seen++; seen > limit {
				return fmt.Errorf("%s has more than %d entries below the protected and hidden folders, too many to check for hard links; hide or move what does not need protecting", folder, limit)
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			info, err := entry.Info()
			if err != nil || info.Mode().Perm()&0o222 != 0 || !underAny(objectStores, path) {
				return CheckLinks([]string{path})
			}
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 {
				id := [2]uint64{uint64(stat.Dev), stat.Ino}
				if objects[id] == nil {
					objects[id] = &object{links: uint64(stat.Nlink), names: map[string]bool{}}
				}
				objects[id].names[path] = true
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for id, found := range objects {
		if uint64(len(found.names)) == found.links {
			continue
		}
		path := slices.Min(slices.Collect(maps.Keys(found.names)))
		return fmt.Errorf("the object file %s has %d hard links but %d names below the repositories' objects folders; %s. A local clone shares objects by hard link: clone with `git clone --no-hardlinks` while the sandbox is on, or remove the extra link",
			path, found.links, len(found.names), otherNameOf(workspace, id, objectStores, limit))
	}
	return nil
}

// otherNameOf says where the inode id has a name besides those below objectStores: a path of the
// workspace if the search finds one, else "outside the workspace".
func otherNameOf(workspace string, id [2]uint64, objectStores []string, limit int) string {
	other := ""
	seen := 0
	_ = filepath.WalkDir(workspace, func(path string, entry fs.DirEntry, err error) error {
		if seen++; err != nil || seen > limit || other != "" {
			return fs.SkipAll
		}
		if !entry.Type().IsRegular() || underAny(objectStores, path) {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && [2]uint64{uint64(stat.Dev), stat.Ino} == id {
				other = path
			}
		}
		return nil
	})
	if other == "" {
		return "another name is outside the workspace"
	}
	return "another name is " + other
}

func underAny(folders []string, path string) bool {
	return slices.ContainsFunc(folders, func(folder string) bool { return Within(folder, path) })
}

// MaxGitWalk is how many entries FindGitDirs looks at before it gives up.
const MaxGitWalk = 1_000_000

// FindGitDirs returns the git folders that must be read-only in the container: every `.git` in
// the workspace, nested repositories included, and for a `.git` file (a worktree or submodule)
// the git dir it names and that one's common dir. The walk does not follow symlinks (a `.git`
// that is one is returned as it is, for the caller to refuse) and fails past limit entries: a
// tree too big to search is not one to trust.
func FindGitDirs(workspace string, limit int) ([]string, error) {
	var dirs []string
	seen := 0
	err := filepath.WalkDir(workspace, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if seen++; seen > limit {
			return fmt.Errorf("%s has more than %d entries, too many to search for repositories; move what does not belong in the workspace", workspace, limit)
		}
		if entry.Name() != ".git" {
			return nil
		}
		dirs = append(dirs, path)
		if entry.Type().IsRegular() {
			gitDir, err := readGitFile(path)
			if err != nil {
				return err
			}
			dirs = append(dirs, gitDir)
			if commonDir := commonDirOf(gitDir); commonDir != "" {
				dirs = append(dirs, commonDir)
			}
		}
		if entry.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	return dirs, err
}

// commonDirOf returns the common dir a worktree's git dir names, "" when it has none.
func commonDirOf(gitDir string) string {
	content, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	commonDir := strings.TrimSpace(string(content))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitDir, commonDir)
	}
	return filepath.Clean(commonDir)
}

// Dirs returns the repository's git dir and its common dir: what a command must not write,
// wherever the repository lies.
func (r Repository) Dirs() []string {
	if r.GitDir == "" {
		return nil
	}
	dirs := []string{r.GitDir}
	if commonDir := commonDirOf(r.GitDir); commonDir != "" {
		dirs = append(dirs, commonDir)
	}
	return dirs
}

// readGitFile returns the git dir a `.git` file (a worktree or submodule) names.
func readGitFile(dotGit string) (string, error) {
	content, err := os.ReadFile(dotGit)
	if err != nil {
		return "", err
	}
	target, found := strings.CutPrefix(strings.TrimSpace(string(content)), "gitdir:")
	if !found {
		return "", fmt.Errorf("%s is neither a folder nor a gitdir file", dotGit)
	}
	gitDir := strings.TrimSpace(target)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(filepath.Dir(dotGit), gitDir)
	}
	return filepath.Clean(gitDir), nil
}

// Repository is the git repository a workspace is in, as it was when a run started. The zero
// value is "none".
type Repository struct {
	// GitDir and WorkTree are what GIT_DIR and GIT_WORK_TREE are set to.
	GitDir   string `json:"git_dir,omitempty"`
	WorkTree string `json:"work_tree,omitempty"`
}

// FindRepository looks for the repository of from the way git does, a `.git` folder or file in
// from or a folder above it, but only once: the result is pinned for the run, so a `.git` a
// command plants later is never found by the harness's own git.
func FindRepository(from string) (Repository, error) {
	for dir := from; ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		info, err := os.Lstat(dotGit)
		switch {
		case err == nil && info.IsDir():
			return Repository{GitDir: dotGit, WorkTree: dir}, nil
		case err == nil:
			gitDir, err := readGitFile(dotGit)
			if err != nil {
				return Repository{}, err
			}
			return Repository{GitDir: gitDir, WorkTree: dir}, nil
		case !errors.Is(err, os.ErrNotExist):
			return Repository{}, err
		}
		if filepath.Dir(dir) == dir {
			return Repository{}, nil
		}
	}
}
