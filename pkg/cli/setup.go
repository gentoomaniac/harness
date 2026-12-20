package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// Env is what every command shares: the global flags and where output goes. Human output goes
// to Stdout; warnings and logs go to Stderr.
type Env struct {
	// Workspace is --workspace: it replaces workspace.root of the config, or, with no
	// harness.toml at all, is the workspace.
	Workspace string
	// Version is the harness build, recorded in state.json.
	Version string
	Stdout  io.Writer
	Stderr  io.Writer
	// Executable is the binary that detached runs start; empty means this process's binary.
	// Only tests set it.
	Executable string
}

// ParseVars turns --var values "k=v" into a map. The last of a repeated name wins.
func ParseVars(pairs []string) (map[string]string, error) {
	vars := map[string]string{}
	for _, pair := range pairs {
		name, value, ok := strings.Cut(pair, "=")
		if !ok || name == "" {
			return nil, fmt.Errorf("--var %q: use name=value", pair)
		}
		vars[name] = value
	}
	return vars, nil
}

// errNoConfig means no harness.toml was found in any of the places looked at.
var errNoConfig = errors.New("no harness.toml found")

// findConfig returns the config file: the explicit one, else the first harness.toml in the
// current directory, next to the run sheet (if there is one) and in the --workspace folder.
func (e Env) findConfig(explicit, sheetPath string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	candidates := []string{config.FileName}
	if sheetPath != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(sheetPath), config.FileName))
	}
	if e.Workspace != "" {
		candidates = append(candidates, filepath.Join(e.Workspace, config.FileName))
	}
	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w (looked at %s); pass --config", errNoConfig, strings.Join(candidates, ", "))
}

// loadConfig finds and loads the config, with --workspace applied.
func (e Env) loadConfig(explicit, sheetPath string) (*config.Config, error) {
	path, err := e.findConfig(explicit, sheetPath)
	if err != nil {
		return nil, err
	}
	return config.LoadWithWorkspace(path, e.Workspace)
}

// LoadConfig finds and loads the config like the commands do: the explicit path, else
// harness.toml in the current directory or the --workspace folder.
func (e Env) LoadConfig(explicit string) (*config.Config, error) { return e.loadConfig(explicit, "") }

// OpenRun opens the run with the given id, or the latest run when id is empty.
func (e Env) OpenRun(id string) (*rundir.Run, error) { return e.openRun(id) }

// workspace returns the workspace root and deny list that the commands working on existing
// runs need. It comes from the config; with --workspace and no config file it is that folder.
func (e Env) workspace(explicitConfig string) (root string, deny []string, err error) {
	cfg, err := e.loadConfig(explicitConfig, "")
	if errors.Is(err, errNoConfig) && e.Workspace != "" {
		root, err = filepath.Abs(e.Workspace)
		return root, nil, err
	}
	if err != nil {
		return "", nil, err
	}
	return cfg.Workspace.Root, cfg.Workspace.Deny, nil
}

// openRun opens the run with the given id, or the latest one when id is empty.
func (e Env) openRun(id string) (*rundir.Run, error) {
	root, deny, err := e.workspace("")
	if err != nil {
		return nil, err
	}
	if id == "" {
		return rundir.Latest(root, deny)
	}
	return rundir.Open(root, deny, id)
}
