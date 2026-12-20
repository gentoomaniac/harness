package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gentoomaniac/harness/pkg/sandbox"
)

// The values of [sandbox] mode, backend and network.
const (
	SandboxOn  = "on"
	SandboxOff = "off"

	BackendPodman = "podman"

	NetworkNone  = "none"
	NetworkPasta = "pasta"
	NetworkHost  = "host"
)

// DefaultSandboxImage is the image of the base Containerfile the harness ships; `harness
// sandbox build` tags it.
const DefaultSandboxImage = "localhost/harness-base:latest"

// Size is a number of bytes written as text in the file: "512M", "8G".
type Size int64

// UnmarshalText parses the text form of a Size.
func (s *Size) UnmarshalText(text []byte) error {
	parsed, err := sandbox.ParseSize(string(text))
	if err != nil {
		return err
	}
	*s = Size(parsed)
	return nil
}

// Bytes is the size as a byte count.
func (s Size) Bytes() int64 { return int64(s) }

// Sandbox says where commands run (design.md §14). The sandbox is not complete yet (part 3 of
// task 4b is open), so Mode defaults to off.
type Sandbox struct {
	// Mode is SandboxOn (commands run in containers, failing closed) or SandboxOff.
	Mode string `toml:"mode"`
	// Backend is BackendPodman, the only one built.
	Backend string `toml:"backend"`
	// Image is a local image reference; Containerfile (absolute, or relative to workspace.root)
	// is built by `harness sandbox build` instead. Setting both is an error.
	Image         string `toml:"image"`
	Containerfile string `toml:"containerfile"`
	// Network is NetworkNone, NetworkPasta or NetworkHost (a waiver, reported).
	Network string `toml:"network"`
	// Mounts are host paths bound read-only into every container; Devices are bound as devices.
	Mounts  []string `toml:"mounts"`
	Devices []string `toml:"devices"`
	// MemoryMax, PidsMax and CPUs are the limits of one attempt; a step may set its own.
	MemoryMax Size    `toml:"memory_max"`
	PidsMax   int     `toml:"pids_max"`
	CPUs      float64 `toml:"cpus"`
	// TmpMax is the size of the container's own /tmp; LogMax the size of one attempt's log,
	// enforced by the harness.
	TmpMax Size `toml:"tmp_max"`
	LogMax Size `toml:"log_max"`
	// DiskMinFree, DiskMax, GitDrivers, SocketWalkMax and SkipWalk belong to later parts of the
	// sandbox (design.md §14); they are read and checked, but nothing acts on them yet.
	DiskMinFree   Size     `toml:"disk_min_free"`
	DiskMax       Size     `toml:"disk_max"`
	GitDrivers    []string `toml:"git_drivers"`
	SocketWalkMax int      `toml:"socket_walk_max"`
	SkipWalk      []string `toml:"skip_walk"`
}

// Enabled reports whether commands run in containers.
func (s Sandbox) Enabled() bool { return s.Mode == SandboxOn }

// ValidNetwork reports whether name is a network mode.
func ValidNetwork(name string) bool {
	return slices.Contains([]string{NetworkNone, NetworkPasta, NetworkHost}, name)
}

// resolveSandbox checks the [sandbox] table and makes its paths absolute; the workspace is
// resolved already.
func (c *Config) resolveSandbox() []error {
	s := &c.Sandbox
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf("sandbox."+format, args...)) }

	if s.Mode != SandboxOn && s.Mode != SandboxOff {
		bad("mode: %q is not one of %s, %s", s.Mode, SandboxOn, SandboxOff)
	}
	if s.Backend != BackendPodman {
		bad("backend: %q is not supported; only %s is built", s.Backend, BackendPodman)
	}
	if !ValidNetwork(s.Network) {
		bad("network: %q is not one of %s, %s, %s", s.Network, NetworkNone, NetworkPasta, NetworkHost)
	}
	if err := sandbox.CheckImageRef(s.Image); err != nil {
		bad("image: %v", err)
	}
	if s.Containerfile != "" && s.Image != DefaultSandboxImage {
		bad("image: set either image or containerfile, not both")
	}
	for _, limit := range []struct {
		name  string
		value int64
	}{
		{"memory_max", int64(s.MemoryMax)},
		{"tmp_max", int64(s.TmpMax)},
		{"log_max", int64(s.LogMax)},
		{"disk_min_free", int64(s.DiskMinFree)},
		{"disk_max", int64(s.DiskMax)},
		{"pids_max", int64(s.PidsMax)},
		{"socket_walk_max", int64(s.SocketWalkMax)},
	} {
		if limit.value <= 0 {
			bad("%s: must be greater than 0", limit.name)
		}
	}
	if s.CPUs <= 0 {
		bad("cpus: must be greater than 0")
	}

	if s.Containerfile != "" {
		s.Containerfile = expandHome(s.Containerfile)
		if !filepath.IsAbs(s.Containerfile) {
			s.Containerfile = filepath.Join(c.Workspace.Root, s.Containerfile)
		}
		s.Containerfile = filepath.Clean(s.Containerfile)
	}
	for i, mount := range s.Mounts {
		s.Mounts[i] = expandHome(mount)
		if !filepath.IsAbs(s.Mounts[i]) {
			bad("mounts[%d]: %q must be an absolute path", i, mount)
		}
		s.Mounts[i] = filepath.Clean(s.Mounts[i])
		// Mounted read-only over the workspace, a mount would hide part of it; one that contains
		// the workspace would put the folders around it (and the workspace's own protections) in the container.
		if sandbox.Within(c.Workspace.Root, s.Mounts[i]) || sandbox.Within(s.Mounts[i], c.Workspace.Root) {
			bad("mounts[%d]: %q is inside the workspace or contains it", i, mount)
		}
	}
	for i, device := range s.Devices {
		if err := sandbox.CheckDevice(device); err != nil {
			bad("devices[%d]: %v", i, err)
		}
	}
	if s.Enabled() {
		errs = append(errs, c.checkSheetGlobsForSandbox()...)
	}
	return errs
}

// checkSheetGlobsForSandbox requires every [mcp] sheets glob to start with a folder name:
// those folders are mounted read-only, so a command cannot create a sheet that `harness mcp`
// would later run as trusted (design.md §14).
func (c *Config) checkSheetGlobsForSandbox() []error {
	var errs []error
	for _, pattern := range c.MCP.Sheets {
		if len(sheetFolderOf(pattern)) == 0 {
			errs = append(errs, fmt.Errorf("mcp.sheets: %q needs a static folder prefix (like sheets/*.yaml) when the sandbox is on, so that folder can be mounted read-only", pattern))
		}
	}
	return errs
}

// SheetFolders are the static folder prefixes of the [mcp] sheets globs ("sheets" for
// "sheets/*.yaml"), relative to the workspace root: the folders the sandbox mounts read-only.
func (c *Config) SheetFolders() []string {
	var folders []string
	for _, pattern := range c.MCP.Sheets {
		folder := filepath.Join(sheetFolderOf(pattern)...)
		if folder != "" && !slices.Contains(folders, folder) {
			folders = append(folders, folder)
		}
	}
	return folders
}

// sheetFolderOf returns the leading path segments of a glob that hold no wildcard, without the
// last segment (the file pattern). "sheets/*.yaml" gives ["sheets"], "*.yaml" gives none.
func sheetFolderOf(pattern string) []string {
	segments := strings.Split(pattern, "/")
	var folder []string
	for _, segment := range segments[:len(segments)-1] {
		if strings.ContainsAny(segment, `*?[\`) || segment == "" || segment == "." || segment == ".." {
			break
		}
		folder = append(folder, segment)
	}
	return folder
}

// ImageRef is the image commands run from. With a containerfile it is the `latest` tag that
// `harness sandbox build` gives the project's image, named after the workspace folder.
func (c *Config) ImageRef() string {
	if c.Sandbox.Containerfile == "" {
		return c.Sandbox.Image
	}
	return sandbox.ProjectImageRepo(c.Workspace.Root) + ":latest"
}
