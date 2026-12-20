// Package mcpclient lets a model use the tools of the MCP servers in the config (R16,
// design.md §8). Servers are connected lazily, at the first step that is allowed one of their
// tools; a step is offered only the tools its `model_tools` names, as "<server>.<tool>".
//
// Everything a server says is untrusted text: arguments are checked against the tool's input
// schema before a call, each call has a deadline, and the result goes back to the model with
// control characters escaped, capped by the agent like any tool result. Whatever goes wrong
// (a server that does not start, a call that fails or times out) becomes the tool's error
// answer, never an error of the run.
package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/execx"
	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/tools"
)

const (
	// maxResultBytes is how much of a tool's answer is looked at before the agent caps it
	// further to limits.output_lines and limits.output_bytes.
	maxResultBytes = 64 << 10
	// maxDescriptionRunes cuts a tool's description, which is part of every request.
	maxDescriptionRunes = 500
)

// Manager connects to the configured servers on demand and makes their tools. Make it with
// New and call Close at the end of the run, which stops the servers it started.
type Manager struct {
	servers map[string]config.MCPServer
	// dir is the working directory of stdio servers.
	dir     string
	timeout time.Duration
	// dial makes the transport of a server and the function that ends it; tests replace it.
	dial func(config.MCPServer, string) (mcp.Transport, func(), error)

	mu    sync.Mutex
	conns map[string]*connection
}

// connection is a session with one server and the tools it listed.
type connection struct {
	session *mcp.ClientSession
	tools   map[string]*mcp.Tool
	// stop ends what runs the server (a child process); nil for an HTTP server.
	stop func()
}

// New makes a Manager for servers. Nothing is started or connected. callTimeout bounds each of
// connecting, listing the tools and one tool call; dir is where stdio servers run.
func New(servers []config.MCPServer, dir string, callTimeout time.Duration) *Manager {
	byName := make(map[string]config.MCPServer, len(servers))
	for _, server := range servers {
		byName[server.Name] = server
	}
	return &Manager{servers: byName, dir: dir, timeout: callTimeout, dial: dial, conns: map[string]*connection{}}
}

// Check reports allowed names that name no configured server. It connects to nothing; whether
// a server has the tool is only known once it is asked.
func (m *Manager) Check(allowed []string) error {
	for _, name := range allowed {
		if _, _, ok := m.split(name); !ok {
			return fmt.Errorf("model_tools %q: there is no [[mcp.servers]] entry for it (names are <server>.<tool>)", name)
		}
	}
	return nil
}

// split cuts "<server>.<tool>" at the end of the longest server name that fits.
func (m *Manager) split(name string) (server, tool string, ok bool) {
	for end := len(name) - 1; end > 0; end-- {
		if name[end] != '.' {
			continue
		}
		if _, found := m.servers[name[:end]]; found {
			return name[:end], name[end+1:], true
		}
	}
	return "", "", false
}

// Tools returns the tools of the allowed names (the step's model_tools), connecting to their
// servers if that has not happened yet. A name whose server cannot be reached or does not have
// the tool is left out and told in problems, so the call goes on without it.
func (m *Manager) Tools(ctx context.Context, allowed []string) (offered []tools.Tool, problems []string) {
	for _, name := range allowed {
		serverName, toolName, ok := m.split(name)
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: no such MCP server", name))
			continue
		}
		conn, err := m.connect(ctx, serverName)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		tool, found := conn.tools[toolName]
		if !found {
			problems = append(problems, fmt.Sprintf("%s: server %q has no such tool (it offers %s)", name, serverName, strings.Join(conn.toolNames(), ", ")))
			continue
		}
		made, err := conn.makeTool(name, tool, m.timeout)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		offered = append(offered, made)
	}
	return offered, problems
}

// Close ends every connection and stops the servers this process started.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, conn := range m.conns {
		_ = conn.session.Close()
		if conn.stop != nil {
			conn.stop()
		}
		delete(m.conns, name)
	}
}

// connect returns the connection to a server, opening it the first time.
func (m *Manager) connect(ctx context.Context, name string) (*connection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if conn, ok := m.conns[name]; ok {
		return conn, nil
	}
	server := m.servers[name]
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	transport, stop, err := m.dial(server, m.dir)
	if err != nil {
		return nil, fmt.Errorf("MCP server %q cannot be started: %w", name, err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "1"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		stopQuietly(stop)
		return nil, fmt.Errorf("MCP server %q did not answer: %s", name, model.RedactEndpoint(err.Error()))
	}
	conn := &connection{session: session, tools: map[string]*mcp.Tool{}, stop: stop}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			_ = session.Close()
			stopQuietly(stop)
			return nil, fmt.Errorf("MCP server %q: listing its tools failed: %w", name, err)
		}
		conn.tools[tool.Name] = tool
	}
	m.conns[name] = conn
	return conn, nil
}

func stopQuietly(stop func()) {
	if stop != nil {
		stop()
	}
}

func (c *connection) toolNames() []string {
	names := make([]string, 0, len(c.tools))
	for name := range c.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// makeTool wraps one server tool as a model tool called name ("<server>.<tool>").
func (c *connection) makeTool(name string, tool *mcp.Tool, timeout time.Duration) (tools.Tool, error) {
	schemaJSON, err := json.Marshal(tool.InputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("its input schema cannot be read: %w", err)
	}
	if tool.InputSchema == nil {
		schemaJSON = []byte(`{"type":"object"}`)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		return tools.Tool{}, fmt.Errorf("its input schema is not JSON Schema: %w", err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("its input schema cannot be used: %w", err)
	}
	description := capout.OneLine(tool.Description, maxDescriptionRunes)
	return tools.Tool{
		Def: model.ToolDef{Name: name, Description: description, Parameters: schemaJSON},
		Run: func(ctx context.Context, arguments json.RawMessage) (string, error) {
			return c.call(ctx, tool.Name, resolved, arguments, timeout)
		},
		External: true,
	}, nil
}

// call checks the arguments against the schema, calls the tool within the timeout and turns the
// answer into text for the model.
func (c *connection) call(ctx context.Context, tool string, schema *jsonschema.Resolved, arguments json.RawMessage, timeout time.Duration) (string, error) {
	args := map[string]any{}
	if len(arguments) > 0 && string(arguments) != "null" {
		if err := json.Unmarshal(arguments, &args); err != nil {
			return "", errors.New("the arguments must be a JSON object")
		}
	}
	if err := schema.Validate(args); err != nil {
		return "", fmt.Errorf("the arguments do not fit the tool's input schema: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
			return "", fmt.Errorf("the MCP server did not answer within %s", timeout)
		}
		return "", fmt.Errorf("the MCP server failed the call: %w", err)
	}
	text := resultText(result)
	if result.IsError {
		return "", fmt.Errorf("the tool reported an error: %s", text)
	}
	return text, nil
}

// resultText joins the text of a result, escaped so control characters cannot reach the
// terminal or the model's formatting, and cut to maxResultBytes. Content that is not text is
// named, not passed on.
func resultText(result *mcp.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		} else {
			parts = append(parts, "[content that is not text was left out]")
		}
	}
	if len(parts) == 0 && result.StructuredContent != nil {
		if data, err := json.Marshal(result.StructuredContent); err == nil {
			parts = append(parts, string(data))
		}
	}
	text := capout.TruncateBytes(strings.Join(parts, "\n"), maxResultBytes)
	return capout.Escape(text, "\n\t")
}

// dial makes the transport of a configured server: a child process on stdio, or streamable HTTP.
func dial(server config.MCPServer, dir string) (mcp.Transport, func(), error) {
	if server.URL != "" {
		return &mcp.StreamableClientTransport{Endpoint: server.URL, DisableStandaloneSSE: true, MaxRetries: -1}, nil, nil
	}
	env := make([]string, 0, len(server.Env))
	for key, value := range server.Env {
		env = append(env, key+"="+value)
	}
	sort.Strings(env)
	service, err := execx.StartService(append([]string{server.Command}, server.Args...), dir, env)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.IOTransport{Reader: service.Stdout, Writer: service.Stdin}, service.Stop, nil
}
