package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gentoomaniac/harness/pkg/cli"
)

// binaryPath is the harness binary the tools start as background processes.
var binaryPath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "harness-mcpserver-test")
	if err != nil {
		panic(err)
	}
	binaryPath = filepath.Join(dir, "harness")
	if output, err := exec.Command("go", "build", "-o", binaryPath, "../../cmd/harness").CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		panic("build the harness binary: " + err.Error() + "\n" + string(output))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// workspace is a temp workspace with a config and two sheets: hello (always passes) and look
// (passes once the file marker says ok).
type workspace struct {
	root string
	t    *testing.T
}

const (
	configFile = "[workspace]\nroot = \".\"\n[commands]\nallow = [[\"cat\", \"*\"], [\"echo\", \"*\"]]\n[limits]\ntriage = 0\n[mcp]\nsheets = [\"hello.yaml\", \"look.yaml\", \"sub\", \"link.yaml\", \"nope.yaml\", \"harness/*/*.yaml\"]\n"
	helloSheet = "name: hello\nvars:\n  who: world\nsteps:\n  - id: greet\n    kind: command\n    command: echo hello ${who}\n    expect: {last_line: '^hello'}\n"
	lookSheet  = "name: look\nsteps:\n  - id: look\n    kind: command\n    command: cat marker\n    expect: {last_line: '^ok$'}\n"
)

func newWorkspace(t *testing.T) *workspace {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &workspace{root: root, t: t}
	w.write("harness.toml", configFile)
	w.write("hello.yaml", helloSheet)
	w.write("look.yaml", lookSheet)
	return w
}

func (w *workspace) write(name, content string) {
	w.t.Helper()
	path := filepath.Join(w.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

// connect serves the workspace's MCP server over an in-memory transport and returns a client
// session on it.
func (w *workspace) connect() *mcp.ClientSession {
	w.t.Helper()
	env := cli.Env{Workspace: w.root, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Executable: binaryPath}
	serverSide, clientSide := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	server, err := New(env)
	if err != nil {
		w.t.Fatal(err)
	}
	go func() { _ = server.Run(ctx, serverSide) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = session.Close(); cancel() })
	return session
}

// call calls a tool and returns its structured answer as a map, or the text of its error.
func call(t *testing.T, session *mcp.ClientSession, tool string, arguments map[string]any) (answer map[string]any, errText string) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: arguments})
	if err != nil {
		return nil, err.Error() // refused by the schema, before the tool ran
	}
	if result.IsError {
		return nil, result.Content[0].(*mcp.TextContent).Text
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		t.Fatal(err)
	}
	return answer, ""
}

// waitForStatus polls the status tool until the run has the status and no process drives it
// any more: a resume right after the status changes would find the run still driven, and the
// test's folder must not be removed under a process that is still writing.
func waitForStatus(t *testing.T, session *mcp.ClientSession, id, status string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		last, _ = call(t, session, "status", map[string]any{"run_id": id})
		if last["status"] == status && last["driven"] == false {
			return last
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("run %s did not reach %s; last status %v", id, status, last)
	return nil
}

func TestRunStatusListRunsAndReport(t *testing.T) {
	w := newWorkspace(t)
	session := w.connect()

	started, errText := call(t, session, "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"who": "mcp"}})
	if errText != "" {
		t.Fatal(errText)
	}
	id, _ := started["run_id"].(string)
	if id == "" || !strings.HasPrefix(started["folder"].(string), w.root) {
		t.Fatalf("run answered %v", started)
	}

	status := waitForStatus(t, session, id, "done")
	if status["run_id"] != id || status["sheet"] != filepath.Join(w.root, "hello.yaml") {
		t.Errorf("status = %v", status)
	}
	if latest, _ := call(t, session, "status", nil); latest["run_id"] != id {
		t.Errorf("status without an id = %v, want the latest run", latest["run_id"])
	}

	list, errText := call(t, session, "list_runs", nil)
	runs, _ := list["runs"].([]any)
	if errText != "" || len(runs) != 1 || runs[0].(map[string]any)["run_id"] != id || runs[0].(map[string]any)["status"] != "done" {
		t.Errorf("list_runs = %v, %q", list, errText)
	}

	report, errText := call(t, session, "report", map[string]any{"run_id": id})
	text, _ := report["report"].(string)
	if errText != "" || !strings.Contains(text, "| `greet` | `command` | `ok` |") {
		t.Errorf("report = %q, %q", text, errText)
	}
	if !strings.Contains(text, "# Run report `"+id+"`") || !strings.Contains(text, "## Summary block") {
		t.Errorf("the answer is not the run report:\n%s", text)
	}
}

// A sheet's own harness.toml next to it must not replace the config the server checked it against.
func TestRunUsesTheConfigTheServerStartedWith(t *testing.T) {
	w := newWorkspace(t)
	w.write("sub/hello.yaml", helloSheet)
	w.write("sub/harness.toml", "[workspace]\nroot = \".\"\n") // allows no command
	w.write("harness.toml", configFile+"")                     // replaced below with the sheet listed
	w.write("harness.toml", strings.Replace(configFile, `sheets = [`, `sheets = ["sub/hello.yaml", `, 1))
	session := w.connect()
	started, errText := call(t, session, "run", map[string]any{"sheet": "sub/hello.yaml"})
	if errText != "" {
		t.Fatal(errText)
	}
	waitForStatus(t, session, started["run_id"].(string), "done")
}

func TestReportReadsOnlyTheEndOfTheJournal(t *testing.T) {
	w := newWorkspace(t)
	session := w.connect()
	started, errText := call(t, session, "run", map[string]any{"sheet": "hello.yaml"})
	if errText != "" {
		t.Fatal(errText)
	}
	id := started["run_id"].(string)
	waitForStatus(t, session, id, "done")
	journal, err := os.OpenFile(filepath.Join(w.root, "harness", "runs", id, "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat(`{"type":"warning","message":"`+strings.Repeat("f", 200)+`"}`+"\n", 3000) // 600 KB
	if _, err := journal.WriteString(filler + `{"type":"warning","message":"the very last event"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	journal.Close()

	report, errText := call(t, session, "report", map[string]any{"run_id": id})
	if text, _ := report["report"].(string); errText != "" || !strings.Contains(text, "- warnings: 3001,") {
		t.Errorf("report = %q, %q", text, errText)
	}
	if status, errText := call(t, session, "status", map[string]any{"run_id": id}); errText != "" || status["status"] != "done" {
		t.Errorf("status = %v, %q", status, errText)
	}
	if list, errText := call(t, session, "list_runs", nil); errText != "" || len(list["runs"].([]any)) != 1 {
		t.Errorf("list_runs = %v, %q", list, errText)
	}
}

func TestToolDescriptionsSayWhatACallerNeedsToKnow(t *testing.T) {
	session := newWorkspace(t).connect()
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"run": "[mcp] sheets", "resume": "about a second", "submit_verdict": `"kind": "edit"`}
	for _, tool := range listed.Tools {
		if phrase, ok := want[tool.Name]; ok && !strings.Contains(tool.Description, phrase) {
			t.Errorf("the description of %s lacks %q: %s", tool.Name, phrase, tool.Description)
		}
	}
}

func TestResumeContinuesAStoppedRun(t *testing.T) {
	w := newWorkspace(t)
	session := w.connect()
	started, errText := call(t, session, "run", map[string]any{"sheet": "look.yaml"})
	if errText != "" {
		t.Fatal(errText)
	}
	id := started["run_id"].(string)
	waitForStatus(t, session, id, "stopped")
	w.write("marker", "ok\n")

	if _, errText := call(t, session, "resume", map[string]any{"run_id": id}); errText != "" {
		t.Fatal(errText)
	}
	waitForStatus(t, session, id, "done")

	if _, errText := call(t, session, "resume", map[string]any{"run_id": id}); !strings.Contains(errText, "cannot be resumed") {
		t.Errorf("resuming a finished run: %q", errText)
	}
}

func TestRunIsRefusedWithoutAnAllowedSheetList(t *testing.T) {
	w := newWorkspace(t)
	w.write("harness.toml", "[workspace]\nroot = \".\"\n")
	_, errText := call(t, w.connect(), "run", map[string]any{"sheet": "hello.yaml"})
	if !strings.Contains(errText, "[mcp] sheets") {
		t.Errorf("error = %q, want it to tell the owner to list sheets", errText)
	}
}

func TestInvalidInputsAreRefused(t *testing.T) {
	w := newWorkspace(t)
	w.write("sub/inner.yaml", helloSheet)
	w.write("other.yaml", helloSheet)
	w.write("harness/notes/fix.yaml", helloSheet)
	if err := os.MkdirAll(filepath.Join(w.root, "harness", "runs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(w.root, "hello.yaml"), filepath.Join(w.root, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte(helloSheet), 0o644); err != nil {
		t.Fatal(err)
	}
	manyVars := map[string]any{}
	for i := 0; i < maxVars+1; i++ {
		manyVars["v"+string(rune('a'+i%26))+string(rune('a'+i/26))] = "x"
	}
	session := w.connect()

	tests := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"sheet outside the workspace", "run", map[string]any{"sheet": outside}, "outside"},
		{"sheet that climbs out", "run", map[string]any{"sheet": "../" + filepath.Base(outside)}, "outside"},
		{"sheet that is a symlink", "run", map[string]any{"sheet": "link.yaml"}, "link"},
		{"sheet the owner did not list", "run", map[string]any{"sheet": "other.yaml"}, "[mcp] sheets"},
		{"sheet in the run folder", "run", map[string]any{"sheet": "harness/notes/fix.yaml"}, "where the harness"},
		{"sheet that is a folder", "run", map[string]any{"sheet": "sub"}, "regular file"},
		{"sheet that does not exist", "run", map[string]any{"sheet": "nope.yaml"}, "nope.yaml"},
		{"empty sheet", "run", map[string]any{"sheet": ""}, "sheet"},
		{"no sheet", "run", map[string]any{}, "sheet"},
		{"sheet of the wrong type", "run", map[string]any{"sheet": 5}, "sheet"},
		{"sheet with a NUL", "run", map[string]any{"sheet": "hello.yaml\x00x"}, "sheet"},
		{"too many variables", "run", map[string]any{"sheet": "hello.yaml", "vars": manyVars}, "at most"},
		{"oversized variable", "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"who": strings.Repeat("x", maxVarBytes+1)}}, "too long"},
		{"variable name with =", "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"a=b": "x"}}, "variable"},
		{"variable the sheet does not declare", "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"other": "x"}}, "not declared"},
		{"value with a space", "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"who": "a b"}}, "from a caller"},
		{"value with a shell character", "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"who": "$(id)"}}, "from a caller"},
		{"value that starts with a dash", "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"who": "-rf"}}, "from a caller"},
		{"value over 256 characters", "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"who": strings.Repeat("x", 257)}}, "from a caller"},
		{"variable that is no name", "run", map[string]any{"sheet": "hello.yaml", "vars": map[string]any{"1x": "x"}}, "1x"},
		{"run id that climbs", "status", map[string]any{"run_id": "../.."}, "invalid run id"},
		{"run id that does not exist", "report", map[string]any{"run_id": "20200101-000000"}, "not found"},
		{"resume without an id", "resume", map[string]any{}, "run_id"},
		{"resume of a run that does not exist", "resume", map[string]any{"run_id": "20200101-000000"}, "not found"},
		{"list limit too big", "list_runs", map[string]any{"limit": 1000}, "limit"},
		{"list limit negative", "list_runs", map[string]any{"limit": -1}, "limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			answer, errText := call(t, session, tt.tool, tt.args)
			if errText == "" || !strings.Contains(errText, tt.want) {
				t.Errorf("answer %v, error %q; want an error mentioning %q", answer, errText, tt.want)
			}
		})
	}
	if ids, _ := os.ReadDir(filepath.Join(w.root, "harness", "runs")); len(ids) != 0 {
		t.Errorf("refused calls left %d run folders", len(ids))
	}
}

// A verdict folder that is a link to another folder of the workspace excludes the sheets of the
// folder it points to, not only those named through the link.
func TestSheetInTheTargetOfASymlinkedVerdictFolderIsRefused(t *testing.T) {
	w := newWorkspace(t)
	w.write("harness.toml", "[workspace]\nroot = \".\"\n[judge]\nverdict_dir = \"verdicts/{run}\"\n[mcp]\nsheets = [\"real/*.yaml\"]\n")
	w.write("real/judge.yaml", helloSheet)
	if err := os.Symlink(filepath.Join(w.root, "real"), filepath.Join(w.root, "verdicts")); err != nil {
		t.Fatal(err)
	}
	_, errText := call(t, w.connect(), "run", map[string]any{"sheet": "real/judge.yaml"})
	if !strings.Contains(errText, "where the harness and judges write") {
		t.Errorf("error = %q", errText)
	}
}

func TestServerDoesNotStartWithoutALoadableConfig(t *testing.T) {
	empty := t.TempDir()
	if _, err := New(cli.Env{Workspace: empty, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}); err == nil {
		t.Error("New without a harness.toml succeeded")
	}
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "harness.toml"), []byte("[mcp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cli.Env{Workspace: broken, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}); err == nil {
		t.Error("New with a harness.toml that does not parse succeeded")
	}
}
