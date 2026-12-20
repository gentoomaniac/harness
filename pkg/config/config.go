// Package config loads and validates harness.toml: the model, limits, judge, workspace,
// command allowlist and MCP servers that belong to a project but not to one run sheet.
package config

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// FileName is the config file looked up next to the run sheet.
const FileName = "harness.toml"

// Supported values of model.api and judge.mode.
const (
	APIOllama = "ollama"
	APIOpenAI = "openai"
	// APIReplay plays back recorded answers from the file model.endpoint names; for tests and
	// examples.
	APIReplay = "replay"

	JudgeModeStop = "stop"
	JudgeModeCall = "call"
)

// The smallest output limits that leave a model something to read: an excerpt needs room for
// its lines and its closing notice.
const (
	minOutputLines = 5
	minOutputBytes = 512
)

// The placeholders of judge.command and judge.verdict_dir: the packet path, the number of the
// judge round and the run id. judge.command also takes the folder the verdict goes to.
const (
	PacketPlaceholder     = "{packet}"
	RoundPlaceholder      = "{round}"
	RunPlaceholder        = "{run}"
	VerdictDirPlaceholder = "{verdict_dir}"
)

// Config is the content of harness.toml, with defaults filled in and paths made absolute.
type Config struct {
	Model     Model     `toml:"model"`
	Limits    Limits    `toml:"limits"`
	Judge     Judge     `toml:"judge"`
	Workspace Workspace `toml:"workspace"`
	Commands  Commands  `toml:"commands"`
	MCP       MCP       `toml:"mcp"`
	Git       Git       `toml:"git"`
	Sandbox   Sandbox   `toml:"sandbox"`
}

// Model says which chat endpoint executes the small judgement calls.
type Model struct {
	// Endpoint is the server's base URL; for APIReplay the replay file, made absolute relative
	// to the config file.
	Endpoint string `toml:"endpoint"`
	// API is APIOllama (native /api/chat), APIOpenAI (/v1/chat/completions) or APIReplay.
	API  string `toml:"api"`
	Name string `toml:"name"`
	// Context is the context window in tokens, sent as num_ctx.
	Context int `toml:"context"`
	// Temperature and Seed are sent with every request; 0 and 0 make calls as repeatable as the
	// server allows.
	Temperature float64 `toml:"temperature"`
	Seed        int     `toml:"seed"`
	// MaxResponseBytes is the most the harness reads from one answer of the server; a larger
	// answer is an error.
	MaxResponseBytes int `toml:"max_response_bytes"`
}

// Limits are the counters of design.md §5.
type Limits struct {
	Nudges      int `toml:"nudges"`
	Triage      int `toml:"triage"`
	ToolRounds  int `toml:"tool_rounds"`
	JudgeRounds int `toml:"judge_rounds"`
	OutputLines int `toml:"output_lines"`
	OutputBytes int `toml:"output_bytes"`
	// ToolCallsPerResponse and ToolCalls bound the tool calls of one model answer and of one
	// whole model call; ModelCallTimeout bounds the time of a model call.
	ToolCallsPerResponse int      `toml:"tool_calls_per_response"`
	ToolCalls            int      `toml:"tool_calls"`
	ModelCallTimeout     Duration `toml:"model_call_timeout"`
	// FixesPerRound is the most edits one fixes.json may hold and FixBytes the largest
	// fixes.json, and the largest file an edit may change.
	FixesPerRound int `toml:"fixes_per_round"`
	FixBytes      int `toml:"fix_bytes"`
}

// Duration is a time span written as a string in the file: "90s", "5m".
type Duration time.Duration

// UnmarshalText parses the string form of a Duration.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

// Std is the duration as a time.Duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }

// Judge says what happens when a run escalates.
type Judge struct {
	// Mode is JudgeModeStop (wait for a verdict handed in from outside) or JudgeModeCall.
	Mode string `toml:"mode"`
	// Command is run in mode call; {packet}, {round}, {run} and {verdict_dir} are replaced by
	// the packet path, the round number, the run id and VerdictDir (resolved). Each placeholder
	// fills a part of one argument: the value never splits.
	Command string `toml:"command"`
	// VerdictDir is the folder the judge writes verdict.md and fixes.json into, and where the
	// harness reads them back; {packet}, {round} and {run} are replaced. Empty means the
	// round folder, judge/round-<n> in the run folder. A relative path is relative to the
	// working directory; the folder must lie in the workspace.
	VerdictDir string `toml:"verdict_dir"`
}

// Workspace is where commands run and what the harness may touch.
type Workspace struct {
	// Root is an absolute path to an existing directory.
	Root string `toml:"root"`
	// CWD is the working directory for commands, relative to Root (default: Root itself).
	CWD string `toml:"cwd"`
	// Deny are absolute paths that stay forbidden even inside Root.
	Deny []string `toml:"deny"`
}

// Commands is the allowlist of commands a run sheet may start.
type Commands struct {
	// Allow holds argv patterns, stored as written; pkg/execx matches them.
	Allow [][]string `toml:"allow"`
}

// MCP lists the MCP servers whose tools a model may be offered.
type MCP struct {
	// CallTimeout bounds connecting to a server, listing its tools and each tool call.
	CallTimeout Duration `toml:"call_timeout"`
	// Sheets are the run sheets `harness mcp` may start for a caller: globs (path.Match
	// syntax, so * does not cross a /) relative to the workspace root. Empty means none.
	Sheets  []string    `toml:"sheets"`
	Servers []MCPServer `toml:"servers"`
}

// MCPServer is an MCP server started over stdio (Command, Args, Env) or reached by URL.
type MCPServer struct {
	Name    string            `toml:"name"`
	Command string            `toml:"command"`
	Args    []string          `toml:"args"`
	URL     string            `toml:"url"`
	Env     map[string]string `toml:"env"`
}

// Git is how the harness's own git commands (the `commit` step) identify themselves. They run
// without the user's and the system's git config, so the identity must come from here.
type Git struct {
	// Author is "Name <email>"; it is used as author and committer.
	Author string `toml:"author"`
	// DefaultAuthor is true when the file has no [git] author, so Author is the built-in
	// default; the CLI warns about that before a run with a commit step.
	DefaultAuthor bool `toml:"-" json:"-"`
}

var authorPattern = regexp.MustCompile(`^([^<>]*[^<>\s])\s*<([^<>@\s]+@[^<>\s]+)>$`)

// Identity splits Author into name and email; both are empty when Author is not "Name <email>"
// (Load rejects that).
func (g Git) Identity() (name, email string) {
	match := authorPattern.FindStringSubmatch(strings.TrimSpace(g.Author))
	if match == nil {
		return "", ""
	}
	return match[1], match[2]
}

// WorkDir is the absolute directory commands run in.
func (w Workspace) WorkDir() string { return filepath.Join(w.Root, w.CWD) }

// defaults are the values of design.md; keys in the file overwrite them.
func defaults() Config {
	return Config{
		Model: Model{Endpoint: "http://127.0.0.1:11434", API: APIOllama, Name: "gpt-oss:20b", Context: 32768, MaxResponseBytes: 8 << 20},
		Limits: Limits{
			Nudges: 2, Triage: 1, ToolRounds: 12, JudgeRounds: 3,
			OutputLines: 40, OutputBytes: 4096,
			ToolCallsPerResponse: 8, ToolCalls: 24, ModelCallTimeout: Duration(5 * time.Minute),
			FixesPerRound: 20, FixBytes: 1 << 20,
		},
		Judge: Judge{Mode: JudgeModeStop},
		MCP:   MCP{CallTimeout: Duration(time.Minute)},
		Git:   Git{Author: "harness <harness@localhost>", DefaultAuthor: true},
		Sandbox: Sandbox{
			Mode: SandboxOff, Backend: BackendPodman, Image: DefaultSandboxImage, Network: NetworkNone,
			TmpMax: 1 << 30, DiskMinFree: 10 << 30, DiskMax: 20 << 30, LogMax: 64 << 20, MemoryMax: 8 << 30,
			PidsMax: 512, CPUs: 4, SocketWalkMax: 200_000,
		},
	}
}

// Locate returns the config path: explicit (from --config) if given, else harness.toml in the
// directory of the run sheet.
func Locate(sheetPath, explicit string) string {
	if explicit != "" {
		return explicit
	}
	return filepath.Join(filepath.Dir(sheetPath), FileName)
}

// Load reads, completes and validates the config file at path. Unknown keys are errors. All
// problems found are reported together.
func Load(path string) (*Config, error) {
	return LoadWithWorkspace(path, "")
}

// LoadWithWorkspace is Load with workspace.root set to root (from --workspace) unless root is
// empty; the file may then leave workspace.root out.
func LoadWithWorkspace(path, root string) (*Config, error) {
	cfg := defaults()
	meta, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, key := range undecoded {
			keys[i] = key.String()
		}
		return nil, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	if meta.IsDefined("git", "author") {
		cfg.Git.DefaultAuthor = false
	}
	if root != "" {
		cfg.Workspace.Root = root
	}
	if cfg.Model.API == APIReplay && !filepath.IsAbs(cfg.Model.Endpoint) {
		cfg.Model.Endpoint = filepath.Join(filepath.Dir(path), cfg.Model.Endpoint)
	}
	if err := cfg.finish(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &cfg, nil
}

// finish expands paths and validates; the workspace is checked on disk.
func (c *Config) finish() error {
	var errs []error
	errs = append(errs, c.validateSimple()...)
	errs = append(errs, c.resolveWorkspace()...)
	if len(errs) == 0 {
		errs = append(errs, c.resolveSandbox()...)
	}
	return errors.Join(errs...)
}

func (c *Config) validateSimple() []error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !slices.Contains([]string{APIOllama, APIOpenAI, APIReplay}, c.Model.API) {
		bad("model.api: %q is not one of %s, %s, %s", c.Model.API, APIOllama, APIOpenAI, APIReplay)
	}
	if c.Model.Temperature < 0 {
		bad("model.temperature: must not be negative")
	}
	if c.Model.Endpoint == "" {
		bad("model.endpoint: must not be empty")
	}
	if c.Model.Context <= 0 {
		bad("model.context: must be greater than 0")
	}
	if c.Model.MaxResponseBytes <= 0 {
		bad("model.max_response_bytes: must be greater than 0")
	}

	l := c.Limits
	limits := []struct {
		name    string
		value   int
		minimum int
	}{
		{"nudges", l.Nudges, 0},
		{"triage", l.Triage, 0},
		{"tool_rounds", l.ToolRounds, 1},
		{"judge_rounds", l.JudgeRounds, 0},
		{"output_lines", l.OutputLines, minOutputLines},
		{"output_bytes", l.OutputBytes, minOutputBytes},
		{"tool_calls_per_response", l.ToolCallsPerResponse, 1},
		{"tool_calls", l.ToolCalls, 1},
		{"fixes_per_round", l.FixesPerRound, 1},
		{"fix_bytes", l.FixBytes, 1},
	}
	for _, limit := range limits {
		switch {
		case limit.value < 0:
			bad("limits.%s: must not be negative", limit.name)
		case limit.value < limit.minimum && limit.minimum == 1:
			bad("limits.%s: must be greater than 0", limit.name)
		case limit.value < limit.minimum && limit.minimum > 1:
			bad("limits.%s: must be at least %d, or a model sees too little to work with", limit.name, limit.minimum)
		}
	}

	if l.ModelCallTimeout <= 0 {
		bad("limits.model_call_timeout: must be greater than 0")
	}

	switch c.Judge.Mode {
	case JudgeModeStop:
	case JudgeModeCall:
		if c.Judge.Command == "" {
			bad("judge.command: required when judge.mode is %q", JudgeModeCall)
		} else if !strings.Contains(c.Judge.Command, PacketPlaceholder) {
			bad("judge.command: must contain %s, where the packet path goes", PacketPlaceholder)
		}
	default:
		bad("judge.mode: %q is not one of %s, %s", c.Judge.Mode, JudgeModeStop, JudgeModeCall)
	}
	if err := checkPlaceholders(c.Judge.VerdictDir, PacketPlaceholder, RoundPlaceholder, RunPlaceholder); err != nil {
		bad("judge.verdict_dir: %v", err)
	}
	if err := checkPlaceholders(c.Judge.Command, PacketPlaceholder, RoundPlaceholder, RunPlaceholder, VerdictDirPlaceholder); err != nil {
		bad("judge.command: %v", err)
	}

	if name, _ := c.Git.Identity(); name == "" {
		bad("git.author: %q is not of the form \"Name <email>\"", c.Git.Author)
	}

	for i, entry := range c.Commands.Allow {
		if len(entry) == 0 || entry[0] == "" {
			bad("commands.allow[%d]: must start with a command name", i)
		}
	}
	return append(errs, c.validateMCP()...)
}

// placeholderPattern finds {name} in a value that may hold placeholders.
var placeholderPattern = regexp.MustCompile(`\{[a-z_]*\}`)

// checkPlaceholders fails on a {name} that is not one of known: a typo would otherwise reach
// the judge command as literal text.
func checkPlaceholders(value string, known ...string) error {
	for _, found := range placeholderPattern.FindAllString(value, -1) {
		if !slices.Contains(known, found) {
			return fmt.Errorf("%s is not a placeholder; known are %s", found, strings.Join(known, ", "))
		}
	}
	return nil
}

func (c *Config) validateMCP() []error {
	var errs []error
	if c.MCP.CallTimeout <= 0 {
		errs = append(errs, errors.New("mcp.call_timeout: must be greater than 0"))
	}
	for _, pattern := range c.MCP.Sheets {
		if _, err := path.Match(pattern, ""); err != nil {
			errs = append(errs, fmt.Errorf("mcp.sheets: %q is not a valid pattern: %w", pattern, err))
		}
	}
	seen := map[string]bool{}
	for i, server := range c.MCP.Servers {
		bad := func(format string, args ...any) {
			errs = append(errs, fmt.Errorf("mcp.servers[%d] %q: %s", i, server.Name, fmt.Sprintf(format, args...)))
		}
		if server.Name == "" {
			bad("name: required")
		}
		if seen[server.Name] && server.Name != "" {
			bad("name: duplicate")
		}
		seen[server.Name] = true
		if (server.Command == "") == (server.URL == "") {
			bad("exactly one of command (stdio) and url is required")
		}
	}
	return errs
}

// resolveWorkspace makes the paths absolute and checks that root exists and cwd lies inside it.
func (c *Config) resolveWorkspace() []error {
	w := &c.Workspace
	if w.Root == "" {
		return []error{errors.New("workspace.root: required")}
	}
	root, err := absoluteDir(expandHome(w.Root))
	if err != nil {
		return []error{fmt.Errorf("workspace.root: %w", err)}
	}
	w.Root = root

	cwd := expandHome(w.CWD)
	if filepath.IsAbs(cwd) {
		rel, err := filepath.Rel(root, cwd)
		if err != nil {
			return []error{fmt.Errorf("workspace.cwd: %w", err)}
		}
		cwd = rel
	}
	cwd = filepath.Clean(cwd)
	if !filepath.IsLocal(cwd) {
		return []error{fmt.Errorf("workspace.cwd: %q is outside workspace.root", w.CWD)}
	}
	w.CWD = cwd

	// The symlink check catches a cwd that points out of the root.
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return []error{fmt.Errorf("workspace.root: %w", err)}
	}
	realCWD, err := absoluteDir(w.WorkDir())
	if err != nil {
		return []error{fmt.Errorf("workspace.cwd: %w", err)}
	}
	if rel, err := filepath.Rel(realRoot, realCWD); err != nil || !filepath.IsLocal(rel) {
		return []error{fmt.Errorf("workspace.cwd: %q resolves outside workspace.root", w.CWD)}
	}

	for i, deny := range w.Deny {
		deny = expandHome(deny)
		if !filepath.IsAbs(deny) {
			deny = filepath.Join(root, deny)
		}
		w.Deny[i] = filepath.Clean(deny)
	}
	return nil
}

// absoluteDir returns path as an absolute, symlink-free directory path that must exist.
func absoluteDir(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", real)
	}
	return real, nil
}

// expandHome replaces a leading ~ with the user's home directory.
func expandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, path[1:])
}
