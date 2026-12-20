package mcpserver

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// stdioSession starts `harness mcp` as a child process, as an MCP client would, and connects
// to it over its standard input and output.
func stdioSession(t *testing.T, w *workspace) *mcp.ClientSession {
	t.Helper()
	command := exec.Command(binaryPath, "--workspace", w.root, "mcp")
	command.Dir = w.root
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(context.Background(), &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// The whole way a coordinator uses it: the real binary over stdio, a run that waits for a
// verdict, the verdict, the end of the run.
func TestHarnessMCPOverStdio(t *testing.T) {
	w := judgeWorkspace(t)
	session := stdioSession(t, w)

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	if got := strings.Join(names, " "); got != "list_runs report resume run status submit_verdict" {
		t.Errorf("tools = %s", got)
	}

	started, errText := call(t, session, "run", map[string]any{"sheet": "hello.yaml"})
	if errText != "" {
		t.Fatal(errText)
	}
	helloID := started["run_id"].(string)
	waitForStatus(t, session, helloID, "done")

	started, errText = call(t, session, "run", map[string]any{"sheet": "judge.yaml"})
	if errText != "" {
		t.Fatal(errText)
	}
	judgeID := started["run_id"].(string)
	waitForStatus(t, session, judgeID, "escalated")
	if _, errText := call(t, session, "submit_verdict", map[string]any{"run_id": judgeID, "round": 1, "verdict": "APPROVED"}); errText != "" {
		t.Fatal(errText)
	}
	waitForStatus(t, session, judgeID, "done")

	list, errText := call(t, session, "list_runs", nil)
	runs, _ := list["runs"].([]any)
	if errText != "" || len(runs) != 2 || runs[0].(map[string]any)["run_id"] != judgeID {
		t.Errorf("list_runs = %v, %q", list, errText)
	}
	if _, errText := call(t, session, "run", map[string]any{"sheet": "/etc/passwd"}); errText == "" {
		t.Error("a sheet outside the workspace was started")
	}
}
