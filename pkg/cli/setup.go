package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
	"github.com/gentoomaniac/harness/pkg/sandbox"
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
	// Config is the config file of every command that is not given another with --config.
	// `harness mcp` sets it once at its start, so the tools check and launch with one config.
	Config string
	// Executable is the binary that detached runs start; empty means this process's binary.
	// Only tests set it.
	Executable string
	// SandboxRunner runs podman for the `sandbox` commands; nil means the podman of PATH. Only
	// tests set it.
	SandboxRunner sandbox.Runner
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

// callerValue is what a variable value from an untrusted caller may look like: a short run of
// characters that mean nothing to a shell, a regex or an option parser, and no leading "-".
var callerValue = regexp.MustCompile(`^([A-Za-z0-9._/:=,+@][A-Za-z0-9._/:=,+@-]{0,255})?$`)

// ParseCallerVars turns --caller-var values "k=v" into a map. Unlike --var, whose author owns
// the machine, a caller is not trusted: each name must be declared in the sheet's own vars
// (it only overrides a default the sheet's author made), and each value must match
// callerValue. The engine quotes these values in regexes.
func ParseCallerVars(sheetPath string, pairs []string) (map[string]string, error) {
	vars, err := ParseVars(pairs)
	if err != nil || len(vars) == 0 {
		return vars, err
	}
	declared, err := runsheet.Load(sheetPath, nil)
	if err != nil {
		return nil, err
	}
	for name, value := range vars {
		if _, ok := declared.Vars[name]; !ok {
			return nil, fmt.Errorf("variable %q is not declared in the sheet's vars", name)
		}
		if !callerValue.MatchString(value) {
			return nil, fmt.Errorf("variable %q: a value from a caller is at most 256 characters of letters, digits and . _ / : = , + @ -, and does not start with -", name)
		}
	}
	return vars, nil
}

// errNoConfig means no harness.toml was found in any of the places looked at.
var errNoConfig = errors.New("no harness.toml found")

// findConfig returns the config file: the explicit one, else Env.Config, else the first harness.toml in the
// current directory, next to the run sheet (if there is one) and in the --workspace folder.
func (e Env) findConfig(explicit, sheetPath string) (string, error) {
	if explicit == "" {
		explicit = e.Config
	}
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

// FindConfig returns the absolute path of the config file the commands would use without
// --config and without a sheet: harness.toml in the current directory or the --workspace
// folder.
func (e Env) FindConfig() (string, error) {
	path, err := e.findConfig("", "")
	if err != nil {
		return "", err
	}
	return filepath.Abs(path)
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
