package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// writeConfig writes harness.toml with the given body into a fresh temp dir that also holds a
// workspace/ directory, and returns the config path and the (symlink-free) workspace path.
func writeConfig(t *testing.T, body string) (configPath, workspace string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace = filepath.Join(dir, "workspace")
	if err := os.MkdirAll(filepath.Join(workspace, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	body = strings.ReplaceAll(body, "WORKSPACE", workspace)
	configPath = filepath.Join(dir, FileName)
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return configPath, workspace
}

func TestLoadDefaults(t *testing.T) {
	path, workspace := writeConfig(t, "[workspace]\nroot = \"WORKSPACE\"\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}

	want := defaults()
	want.Workspace = Workspace{Root: workspace, CWD: "."}
	if !reflect.DeepEqual(*cfg, want) {
		t.Errorf("Load() = %+v, want %+v", *cfg, want)
	}
	if cfg.Limits.Nudges != 2 || cfg.Limits.Triage != 1 || cfg.Limits.ToolRounds != 12 ||
		cfg.Limits.JudgeRounds != 3 || cfg.Limits.OutputLines != 40 || cfg.Limits.OutputBytes != 4096 ||
		cfg.Limits.FixesPerRound != 20 || cfg.Limits.FixBytes != 1<<20 ||
		cfg.Judge.Mode != JudgeModeStop || cfg.Model.API != APIOllama {
		t.Errorf("defaults differ from design.md: %+v", cfg)
	}
	if cfg.Workspace.WorkDir() != workspace {
		t.Errorf("WorkDir() = %q, want %q", cfg.Workspace.WorkDir(), workspace)
	}
}

func TestLoadFull(t *testing.T) {
	path, workspace := writeConfig(t, `
[model]
endpoint = "http://example.test:8080"
api = "openai"
name = "other-model"
context = 8192
max_response_bytes = 1048576

[limits]
nudges = 0
triage = 2
tool_rounds = 5
judge_rounds = 4
output_lines = 20
output_bytes = 2048
tool_calls_per_response = 4
tool_calls = 10
model_call_timeout = "90s"
fixes_per_round = 5
fix_bytes = 4096

[judge]
mode = "call"
command = "judge --packet {packet} --out {verdict_dir}"
verdict_dir = "{packet}/verdicts/{run}-{round}"

[workspace]
root = "WORKSPACE"
cwd = "sub"
deny = ["secrets", "WORKSPACE/other/../keys"]

[commands]
allow = [
  ["make", "check"],
  ["scripts/run", "re:^[a-z]+$", "*"],
]

[[mcp.servers]]
name = "docs"
command = "docs-server"
args = ["--stdio"]
env = { TOKEN = "t" }

[[mcp.servers]]
name = "remote"
url = "http://127.0.0.1:9000/mcp"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}

	if cfg.Model != (Model{Endpoint: "http://example.test:8080", API: APIOpenAI, Name: "other-model", Context: 8192, MaxResponseBytes: 1 << 20}) {
		t.Errorf("model = %+v", cfg.Model)
	}
	if cfg.Limits != (Limits{
		Nudges: 0, Triage: 2, ToolRounds: 5, JudgeRounds: 4, OutputLines: 20, OutputBytes: 2048,
		ToolCallsPerResponse: 4, ToolCalls: 10, ModelCallTimeout: Duration(90 * time.Second),
		FixesPerRound: 5, FixBytes: 4096,
	}) {
		t.Errorf("limits = %+v", cfg.Limits)
	}
	if cfg.Judge != (Judge{Mode: JudgeModeCall, Command: "judge --packet {packet} --out {verdict_dir}", VerdictDir: "{packet}/verdicts/{run}-{round}"}) {
		t.Errorf("judge = %+v", cfg.Judge)
	}
	if cfg.Workspace.CWD != "sub" || cfg.Workspace.WorkDir() != filepath.Join(workspace, "sub") {
		t.Errorf("workspace = %+v", cfg.Workspace)
	}
	wantDeny := []string{filepath.Join(workspace, "secrets"), filepath.Join(workspace, "keys")}
	if !reflect.DeepEqual(cfg.Workspace.Deny, wantDeny) {
		t.Errorf("deny = %v, want %v", cfg.Workspace.Deny, wantDeny)
	}
	wantAllow := [][]string{{"make", "check"}, {"scripts/run", "re:^[a-z]+$", "*"}}
	if !reflect.DeepEqual(cfg.Commands.Allow, wantAllow) {
		t.Errorf("allow = %v", cfg.Commands.Allow)
	}
	if len(cfg.MCP.Servers) != 2 || cfg.MCP.Servers[0].Env["TOKEN"] != "t" || cfg.MCP.Servers[1].URL == "" {
		t.Errorf("mcp = %+v", cfg.MCP)
	}
}

func TestReplayEndpointIsRelativeToTheConfigFile(t *testing.T) {
	path, _ := writeConfig(t, "[model]\napi = \"replay\"\nendpoint = \"answers.json\"\ntemperature = 0.2\nseed = 7\n[workspace]\nroot = \"WORKSPACE\"\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if want := filepath.Join(filepath.Dir(path), "answers.json"); cfg.Model.Endpoint != want {
		t.Errorf("endpoint = %q, want %q", cfg.Model.Endpoint, want)
	}
	if cfg.Model.Temperature != 0.2 || cfg.Model.Seed != 7 {
		t.Errorf("model = %+v", cfg.Model)
	}
}

func TestHomeExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	path, _ := writeConfig(t, "[workspace]\nroot = \"~/ws\"\n")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	realHome, _ := filepath.EvalSymlinks(home)
	if cfg.Workspace.Root != filepath.Join(realHome, "ws") {
		t.Errorf("root = %q", cfg.Workspace.Root)
	}
}

func TestAbsoluteCWDInsideRoot(t *testing.T) {
	path, workspace := writeConfig(t, "[workspace]\nroot = \"WORKSPACE\"\ncwd = \"WORKSPACE/sub\"\n")
	cfg, err := Load(path)
	if err != nil || cfg.Workspace.CWD != "sub" || cfg.Workspace.WorkDir() != filepath.Join(workspace, "sub") {
		t.Errorf("Load() = %+v, %v", cfg, err)
	}
}

func TestLoadErrors(t *testing.T) {
	const workspace = "[workspace]\nroot = \"WORKSPACE\"\n"
	tests := []struct {
		name string
		toml string
		want []string
	}{
		{"not toml", "[model", []string{"harness.toml"}},
		{"unknown top-level key", workspace + "colour = 1\n", []string{"unknown keys", "colour"}},
		{"unknown nested key", workspace + "[limits]\nnudge = 1\n", []string{"unknown keys", "limits.nudge"}},
		{"unknown api", workspace + "[model]\napi = \"grpc\"\n", []string{`model.api: "grpc"`}},
		{"empty endpoint", workspace + "[model]\nendpoint = \"\"\n", []string{"model.endpoint"}},
		{"bad context", workspace + "[model]\ncontext = 0\n", []string{"model.context"}},
		{"negative nudges", workspace + "[limits]\nnudges = -1\n", []string{"limits.nudges: must not be negative"}},
		{"output lines below the minimum", workspace + "[limits]\noutput_lines = 4\n", []string{"limits.output_lines: must be at least 5"}},
		{"zero tool calls", workspace + "[limits]\ntool_calls = 0\n", []string{"limits.tool_calls: must be greater than 0"}},
		{"zero tool calls per response", workspace + "[limits]\ntool_calls_per_response = 0\n", []string{"limits.tool_calls_per_response: must be greater than 0"}},
		{"zero fixes per round", workspace + "[limits]\nfixes_per_round = 0\n", []string{"limits.fixes_per_round: must be greater than 0"}},
		{"zero fix bytes", workspace + "[limits]\nfix_bytes = 0\n", []string{"limits.fix_bytes: must be greater than 0"}},
		{"zero model call timeout", workspace + "[limits]\nmodel_call_timeout = \"0s\"\n", []string{"limits.model_call_timeout: must be greater than 0"}},
		{"a timeout that is no duration", workspace + "[limits]\nmodel_call_timeout = \"soon\"\n", []string{"model_call_timeout"}},
		{"zero response limit", workspace + "[model]\nmax_response_bytes = 0\n", []string{"model.max_response_bytes: must be greater than 0"}},
		{"output bytes below the minimum", workspace + "[limits]\noutput_bytes = 511\n", []string{"limits.output_bytes: must be at least 512"}},
		{"zero output lines", workspace + "[limits]\noutput_lines = 0\n", []string{"limits.output_lines: must be at least 5"}},
		{"unknown judge mode", workspace + "[judge]\nmode = \"ask\"\n", []string{`judge.mode: "ask"`}},
		{"call without command", workspace + "[judge]\nmode = \"call\"\n", []string{"judge.command: required"}},
		{"call without placeholder", workspace + "[judge]\nmode = \"call\"\ncommand = \"judge\"\n", []string{"{packet}"}},
		{"unknown placeholder in the verdict dir", workspace + "[judge]\nverdict_dir = \"{packet}/{verdict_dir}\"\n", []string{"judge.verdict_dir: {verdict_dir} is not a placeholder"}},
		{"unknown placeholder in the command", workspace + "[judge]\nmode = \"call\"\ncommand = \"judge {packet} {folder}\"\n", []string{"judge.command: {folder} is not a placeholder"}},
		{"empty allow entry", workspace + "[commands]\nallow = [[]]\n", []string{"commands.allow[0]"}},
		{"no workspace root", "", []string{"workspace.root: required"}},
		{"missing workspace root", "[workspace]\nroot = \"WORKSPACE/nope\"\n", []string{"workspace.root", "no such file"}},
		{"cwd with dotdot", workspace + "cwd = \"../x\"\n", []string{"workspace.cwd", "outside workspace.root"}},
		{"absolute cwd outside", workspace + "cwd = \"/\"\n", []string{"workspace.cwd", "outside workspace.root"}},
		{"cwd missing", workspace + "cwd = \"nope\"\n", []string{"workspace.cwd", "no such file"}},
		{"mcp without name", workspace + "[[mcp.servers]]\ncommand = \"x\"\n", []string{"mcp.servers[0]", "name: required"}},
		{
			"mcp duplicate name",
			workspace + "[[mcp.servers]]\nname = \"a\"\ncommand = \"x\"\n[[mcp.servers]]\nname = \"a\"\ncommand = \"y\"\n",
			[]string{"duplicate"},
		},
		{"mcp sheets with a bad pattern", workspace + "[mcp]\nsheets = [\"[\"]\n", []string{"mcp.sheets", "not a valid pattern"}},
		{"mcp neither command nor url", workspace + "[[mcp.servers]]\nname = \"a\"\n", []string{"exactly one of command"}},
		{"mcp both", workspace + "[[mcp.servers]]\nname = \"a\"\ncommand = \"x\"\nurl = \"u\"\n", []string{"exactly one of command"}},
		{
			"several problems at once",
			workspace + "[model]\napi = \"x\"\n[judge]\nmode = \"y\"\n",
			[]string{"model.api", "judge.mode"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, _ := writeConfig(t, tt.toml)
			_, err := Load(path)
			if err == nil {
				t.Fatal("Load() = nil, want an error")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestCWDSymlinkLeavingRoot(t *testing.T) {
	path, workspace := writeConfig(t, "[workspace]\nroot = \"WORKSPACE\"\ncwd = \"escape\"\n")
	if err := os.Symlink(t.TempDir(), filepath.Join(workspace, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "resolves outside workspace.root") {
		t.Errorf("Load() error = %v", err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), FileName)); err == nil {
		t.Error("Load() of a missing file = nil, want an error")
	}
}

func TestLocate(t *testing.T) {
	tests := []struct{ sheet, explicit, want string }{
		{"/a/b/sheet.yaml", "", "/a/b/harness.toml"},
		{"sheet.yaml", "", "harness.toml"},
		{"/a/b/sheet.yaml", "/x/my.toml", "/x/my.toml"},
	}
	for _, tt := range tests {
		if got := Locate(tt.sheet, tt.explicit); got != tt.want {
			t.Errorf("Locate(%q, %q) = %q, want %q", tt.sheet, tt.explicit, got, tt.want)
		}
	}
}

func TestLoadWithWorkspaceReplacesTheRoot(t *testing.T) {
	path, _ := writeConfig(t, "[workspace]\nroot = \"WORKSPACE\"\n")
	other := t.TempDir()
	cfg, err := LoadWithWorkspace(path, other)
	if err != nil {
		t.Fatal(err)
	}
	if realOther, _ := filepath.EvalSymlinks(other); cfg.Workspace.Root != realOther {
		t.Errorf("root = %q, want %q", cfg.Workspace.Root, realOther)
	}

	noRoot, _ := writeConfig(t, "[limits]\nnudges = 1\n")
	if _, err := Load(noRoot); err == nil {
		t.Error("Load accepted a config without workspace.root")
	}
	if _, err := LoadWithWorkspace(noRoot, other); err != nil {
		t.Errorf("--workspace should stand in for workspace.root: %v", err)
	}
}

func TestSandboxDefaultsAndKeys(t *testing.T) {
	path, workspace := writeConfig(t, "[workspace]\nroot = \"WORKSPACE\"\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sandbox.Enabled() || cfg.Sandbox.Image != DefaultSandboxImage || cfg.Sandbox.MemoryMax.Bytes() != 8<<30 || cfg.Sandbox.LogMax.Bytes() != 64<<20 {
		t.Errorf("defaults = %+v", cfg.Sandbox)
	}

	path, workspace = writeConfig(t, `[workspace]
root = "WORKSPACE"
[sandbox]
mode = "on"
network = "pasta"
containerfile = "Containerfile.harness"
mounts = ["/opt/toolchain"]
devices = ["/dev/dri"]
memory_max = "2G"
log_max = "1M"
cpus = 0.5
[mcp]
sheets = ["sheets/*.yaml", "sheets/sub/*.yaml"]
`)
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	box := cfg.Sandbox
	if !box.Enabled() || box.Network != NetworkPasta || box.MemoryMax.Bytes() != 2<<30 || box.LogMax.Bytes() != 1<<20 || box.CPUs != 0.5 ||
		box.Containerfile != workspace+"/Containerfile.harness" {
		t.Errorf("sandbox = %+v", box)
	}
	if got := cfg.ImageRef(); got != "localhost/harness-workspace:latest" {
		t.Errorf("ImageRef() = %q", got)
	}
	if got := strings.Join(cfg.SheetFolders(), " "); got != "sheets sheets/sub" {
		t.Errorf("SheetFolders() = %q", got)
	}
}

func TestSandboxErrors(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"mode", "mode = \"maybe\"", "sandbox.mode"},
		{"backend", "backend = \"native\"", "sandbox.backend"},
		{"network", "network = \"lan\"", "sandbox.network"},
		{"size", "memory_max = \"lots\"", "invalid size"},
		{"zero pids", "pids_max = 0", "sandbox.pids_max"},
		{"relative mount", "mounts = [\"opt\"]", "sandbox.mounts[0]"},
		{"device", "devices = [\"/etc\"]", "sandbox.devices[0]"},
		{"device with a way up", "devices = [\"/dev/../etc\"]", "sandbox.devices[0]"},
		{"device with a colon", "devices = [\"/dev/sda:/etc/x\"]", "sandbox.devices[0]"},
		{"mount inside the workspace", "mounts = [\"WORKSPACE/data\"]", "inside the workspace or contains it"},
		{"mount that contains the workspace", "mounts = [\"/\"]", "inside the workspace or contains it"},
		{"image that is an option", "image = \"--privileged\"", "not an image reference"},
		{"image and containerfile", "image = \"localhost/x:1\"\ncontainerfile = \"C\"", "either image or containerfile"},
		{"sheet glob without folder", "mode = \"on\"\n[mcp]\nsheets = [\"*.yaml\"]", "static folder prefix"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := "[workspace]\nroot = \"WORKSPACE\"\n[sandbox]\n" + tt.body + "\n"
			path, _ := writeConfig(t, body)
			if _, err := Load(path); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Load() = %v, want an error with %q", err, tt.want)
			}
		})
	}
}
