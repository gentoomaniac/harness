package engine

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// mcpServerEnv makes the test binary run as an MCP server on stdio (see TestMain).
const mcpServerEnv = "ENGINE_TEST_MCP_SERVER"

type echoArgs struct {
	Text string `json:"text"`
}

// runTestMCPServer is the server of these tests: one tool, echo.
func runTestMCPServer() error {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "Echo the text."}, func(_ context.Context, _ *mcp.CallToolRequest, in echoArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + in.Text}}}, nil, nil
	})
	return server.Run(context.Background(), &mcp.StdioTransport{})
}

const mcpWordsSheet = `
name: words
steps:
  - id: rename
    title: Rename the greeting
    kind: edit_from_words
    instruction: Change the greeting from hello to goodbye.
    files: [greeting.txt]
    model_tools: [docs.echo]
    verify:
      command: cat greeting.txt
      expect: {contains: 'goodbye'}
    on_fail: escalate
`

func withDocsServer(ws *workspace, command string) {
	ws.cfg.MCP = config.MCP{
		CallTimeout: config.Duration(10e9),
		Servers:     []config.MCPServer{{Name: "docs", Command: command, Env: map[string]string{mcpServerEnv: "1"}}},
	}
}

func TestModelCallsAnMCPToolEndToEnd(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("greeting.txt", "greeting = hello\n")
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	withDocsServer(ws, os.Args[0])
	replay := model.NewReplay(
		model.ToolResponse("docs__echo", `{"text":"hi"}`),
		editCall(`{"file":"greeting.txt","old":"hello","new":"goodbye"}`),
		doneCall("done"))
	engine, run := ws.engine(mcpWordsSheet, func(o *Options) { o.Model = replay })

	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}

	requests := replay.Requests()
	var offered []string
	for _, def := range requests[0].Tools {
		offered = append(offered, def.Name)
	}
	if !strings.Contains(strings.Join(offered, ","), "docs__echo") {
		t.Errorf("the model was offered %v", offered)
	}
	answer := requests[1].Messages[len(requests[1].Messages)-1]
	if answer.Role != model.RoleTool || answer.Content != "echo: hi" {
		t.Errorf("the MCP answer reached the model as %+v", answer)
	}
	if !strings.Contains(readFile(t, run.Path("model", "rename-1.json")), "echo: hi") {
		t.Error("the call is not in the model record")
	}
	if countType(eventTypes(t, run), rundir.EventMCPCall) != 1 {
		t.Errorf("events = %v", eventTypes(t, run))
	}
}

func TestMissingMCPServerLeavesTheToolOutAndTheRunGoesOn(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("greeting.txt", "greeting = hello\n")
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	withDocsServer(ws, "/nonexistent/mcp-server")
	replay := model.NewReplay(
		editCall(`{"file":"greeting.txt","old":"hello","new":"goodbye"}`),
		doneCall("done"))
	engine, run := ws.engine(mcpWordsSheet, func(o *Options) { o.Model = replay })

	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, def := range replay.Requests()[0].Tools {
		if def.Name == "docs__echo" {
			t.Error("a tool of a server that did not start was offered")
		}
	}
	if countType(eventTypes(t, run), rundir.EventWarning) != 1 {
		t.Errorf("events = %v", eventTypes(t, run))
	}
}

func TestModelToolsNamingAnUnknownServerRefusesTheEngine(t *testing.T) {
	ws := newWorkspace(t)
	run, err := rundir.Create(ws.root, ws.cfg.Workspace.Deny)
	if err != nil {
		t.Fatal(err)
	}
	sheet, err := runsheet.Parse([]byte(mcpWordsSheet), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(Options{Config: ws.cfg, Sheet: sheet, SheetPath: "sheet.yaml", Run: run, Model: model.NewReplay()})
	if err == nil || !strings.Contains(err.Error(), "docs.echo") || !strings.Contains(err.Error(), "step rename") {
		t.Errorf("New = %v, want an error naming the step and docs.echo", err)
	}
}
