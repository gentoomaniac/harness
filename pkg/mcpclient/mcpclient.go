// Package mcpclient lets a model use the tools of the MCP servers in the config (R16,
// design.md §8). Servers are connected lazily, at the first step that is allowed one of their
// tools; a step is offered only the tools its `model_tools` names, written "<server>.<tool>".
//
// The model is offered a tool as "<server>__<tool>", not "<server>.<tool>" as a sheet names
// it: OpenAI-compatible APIs allow only letters, digits, _ and - in a function name, at most 64.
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
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	// The catalog of a server is untrusted too: how much of it is looked at. A tool over a
	// limit is left out of the catalog and said so; it is never cut.
	maxToolsPerServer = 256
	maxToolPages      = 16
	maxSchemaBytes    = 16 << 10
	maxDescription    = 1 << 10
	maxToolNameBytes  = 128
	// maxErrorRunes caps an error text that came from outside.
	maxErrorRunes = 500
)

// Manager connects to the configured servers on demand and makes their tools. Make it with
// New and call Close at the end of the run, which stops the servers it started.
type Manager struct {
	servers map[string]config.MCPServer
	// dir is the working directory of stdio servers.
	dir     string
	timeout time.Duration
	// dial makes the transport of a server and the child process behind it (nil for an HTTP
	// server); tests replace it.
	dial func(config.MCPServer, string) (mcp.Transport, *execx.Service, error)

	mu    sync.Mutex
	conns map[string]*connection
}

// connection is a session with one server and the tools it listed.
type connection struct {
	session *mcp.ClientSession
	tools   map[string]*mcp.Tool
	// say makes the text of an error from outside fit to print (see errorSayer).
	say func(error) string
	// service is the child process of a stdio server; nil for an HTTP server.
	service *execx.Service
	// dead is set when the server was killed because a call or the connecting did not finish
	// in time: the SDK writes to the child's stdin without a deadline, so only killing the
	// process unblocks a write to a server that stopped reading.
	dead atomic.Bool

	// made are the model tools converted so far, by the server's name for the tool: a step's
	// every model call asks for them again, and converting parses and resolves a schema.
	madeMu sync.Mutex
	made   map[string]tools.Tool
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

// maxModelNameBytes is the longest function name the model APIs take.
const maxModelNameBytes = 64

// modelName is the name the model sees for a server's tool: the two names joined with "__",
// every character the APIs do not take replaced by "_".
func modelName(server, tool string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return r
		}
		return '_'
	}, server+"__"+tool)
}

// Check reports allowed names that cannot be offered: one that names no configured server, one
// whose model name is too long, and two that end up with the same model name. It connects to
// nothing; whether a server has the tool is only known once it is asked.
func (m *Manager) Check(allowed []string) error {
	seen := map[string]string{}
	for _, name := range allowed {
		server, tool, ok := m.split(name)
		if !ok {
			return fmt.Errorf("model_tools %q: there is no [[mcp.servers]] entry for it (names are <server>.<tool>)", name)
		}
		offered := modelName(server, tool)
		if len(offered) > maxModelNameBytes {
			return fmt.Errorf("model_tools %q: the model would see it as %q, over the %d characters a function name may have; rename the server", name, offered, maxModelNameBytes)
		}
		if other, taken := seen[offered]; taken && other != name {
			return fmt.Errorf("model_tools %q and %q both become %q for the model; allow only one of them", other, name, offered)
		}
		seen[offered] = name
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
// the tool is left out and told in problems, so the call goes on without it; so are the tools
// a server's catalog left out when it was read (once per server).
func (m *Manager) Tools(ctx context.Context, allowed []string) (offered []tools.Tool, problems []string) {
	for _, name := range allowed {
		serverName, toolName, ok := m.split(name)
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: no such MCP server", name))
			continue
		}
		conn, notes, err := m.connect(ctx, serverName)
		problems = append(problems, notes...)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		tool, found := conn.tools[toolName]
		if !found {
			problems = append(problems, fmt.Sprintf("%s: server %q has no such tool (it offers %s)", name, serverName, capout.OneLine(strings.Join(conn.toolNames(), ", "), maxErrorRunes)))
			continue
		}
		made, err := conn.makeTool(modelName(serverName, toolName), tool, m.timeout)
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
		conn.stop()
		delete(m.conns, name)
	}
}

// connect returns the connection to a server, opening it the first time; notes tell what
// the catalog it read left out, and are only given then.
func (m *Manager) connect(ctx context.Context, name string) (conn *connection, notes []string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if conn, ok := m.conns[name]; ok {
		return conn, nil, nil
	}
	server := m.servers[name]
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	transport, service, err := m.dial(server, m.dir)
	if err != nil {
		return nil, nil, fmt.Errorf("MCP server %q cannot be started: %s", name, errorSayer(server)(err))
	}
	conn = &connection{service: service, tools: map[string]*mcp.Tool{}, made: map[string]tools.Tool{}, say: errorSayer(server)}
	release := conn.killWhenDone(ctx)
	defer release()
	client := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "1"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		conn.stop()
		return nil, nil, fmt.Errorf("MCP server %q did not answer: %s", name, conn.say(err))
	}
	conn.session = session
	if notes, err = conn.readCatalog(ctx, name); err != nil {
		_ = session.Close()
		conn.stop()
		return nil, nil, fmt.Errorf("MCP server %q: listing its tools failed: %s", name, conn.say(err))
	}
	m.conns[name] = conn
	return conn, notes, nil
}

// readCatalog lists the tools of the server, within the limits of maxToolsPerServer and
// maxToolPages, and keeps those that are small enough; notes tell what was left out.
func (c *connection) readCatalog(ctx context.Context, server string) (notes []string, err error) {
	cursor := ""
	for page := 1; ; page++ {
		result, err := c.session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return notes, err
		}
		for _, tool := range result.Tools {
			if len(c.tools) == maxToolsPerServer {
				return append(notes, fmt.Sprintf("server %q lists more than %d tools; the rest is left out", server, maxToolsPerServer)), nil
			}
			if reason := catalogProblem(tool); reason != "" {
				notes = append(notes, fmt.Sprintf("server %q tool %q is left out: %s", server, capout.OneLine(tool.Name, 64), reason))
				continue
			}
			c.tools[tool.Name] = tool
		}
		if result.NextCursor == "" {
			return notes, nil
		}
		if page == maxToolPages {
			return append(notes, fmt.Sprintf("server %q lists more than %d pages of tools; the rest is left out", server, maxToolPages)), nil
		}
		cursor = result.NextCursor
	}
}

// catalogProblem says why a listed tool is too big to be offered, or "" if it is not.
func catalogProblem(tool *mcp.Tool) string {
	schema, err := json.Marshal(tool.InputSchema)
	var unsafe string
	if err == nil {
		unsafe = unsafeSchema(schema)
	}
	switch {
	case len(tool.Name) > maxToolNameBytes:
		return fmt.Sprintf("its name is over %d bytes", maxToolNameBytes)
	case err != nil:
		return "its input schema cannot be read"
	case len(schema) > maxSchemaBytes:
		return fmt.Sprintf("its input schema is %d bytes, over %d", len(schema), maxSchemaBytes)
	case unsafe != "":
		return unsafe
	case len(capout.Escape(tool.Description, "\n\t")) > maxDescription:
		return fmt.Sprintf("its description is over %d bytes", maxDescription)
	}
	return ""
}

// errorSayer returns what makes the text of an error fit to print, record and show to the
// model. An error that came from a server or its transport can carry anything: the transport
// puts the configured URL into its errors, and a query string, a path or credentials in it may
// be secrets. Go prints the URL in several forms (as configured, normalized, with the password
// masked as user:xxxxx, without its query), so every form is replaced by the server's name, and
// a *url.Error is rewritten to its operation and cause without the URL at all. The text is
// then escaped and cut.
func errorSayer(server config.MCPServer) func(error) string {
	placeholder := "<url of " + server.Name + ">"
	var secrets []string
	if parsed, err := url.Parse(server.URL); err == nil && server.URL != "" {
		withoutQuery := *parsed
		withoutQuery.RawQuery, withoutQuery.ForceQuery, withoutQuery.Fragment = "", false, ""
		secrets = append(secrets, server.URL, parsed.String(), parsed.Redacted(), withoutQuery.String(), withoutQuery.Redacted(),
			parsed.Host+parsed.EscapedPath(), parsed.RawQuery)
		if parsed.User != nil {
			secrets = append(secrets, parsed.User.String())
			if password, ok := parsed.User.Password(); ok {
				secrets = append(secrets, password)
			}
		}
		if parsed.EscapedPath() != "" && parsed.EscapedPath() != "/" {
			secrets = append(secrets, parsed.EscapedPath())
		}
	}
	// The replacer tries its pairs in order at each position: the longest form must come first.
	secrets = slices.DeleteFunc(secrets, func(secret string) bool { return secret == "" })
	slices.SortStableFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, secret := range secrets {
		pairs = append(pairs, secret, placeholder)
	}
	replacer := strings.NewReplacer(pairs...)
	return func(err error) string {
		text := err.Error()
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			text = strings.Replace(text, urlErr.Error(), fmt.Sprintf("%s %s: %v", urlErr.Op, placeholder, urlErr.Err), 1)
		}
		return capout.OneLine(replacer.Replace(text), maxErrorRunes)
	}
}

// stop ends the child process of a stdio server, gracefully.
func (c *connection) stop() {
	if c.service != nil {
		c.service.Stop()
	}
}

// killWhenDone kills a stdio server if ctx ends before the returned release is called, and
// marks the connection dead so that later calls fail at once. release waits for the watcher,
// so a context cancelled after release never kills anything.
func (c *connection) killWhenDone(ctx context.Context) (release func()) {
	if c.service == nil {
		return func() {}
	}
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			c.dead.Store(true)
			c.service.Kill()
		case <-done:
		}
	}()
	return func() {
		close(done)
		<-exited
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

// makeTool wraps one server tool as a model tool called name (its modelName).
func (c *connection) makeTool(name string, tool *mcp.Tool, timeout time.Duration) (tools.Tool, error) {
	c.madeMu.Lock()
	defer c.madeMu.Unlock()
	if made, ok := c.made[tool.Name]; ok {
		return made, nil
	}
	schemaJSON, err := json.Marshal(tool.InputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("its input schema cannot be read: %s", c.say(err))
	}
	if tool.InputSchema == nil {
		schemaJSON = []byte(`{"type":"object"}`)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		return tools.Tool{}, fmt.Errorf("its input schema is not JSON Schema: %s", c.say(err))
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("its input schema cannot be used: %s", c.say(err))
	}
	description := capout.OneLine(tool.Description, maxDescription)
	made := tools.Tool{
		Def: model.ToolDef{Name: name, Description: description, Parameters: schemaJSON},
		Run: func(ctx context.Context, arguments json.RawMessage) (string, error) {
			return c.call(ctx, tool.Name, resolved, arguments, timeout)
		},
		External: true,
	}
	c.made[tool.Name] = made
	return made, nil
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
		return "", fmt.Errorf("the arguments do not fit the tool's input schema: %s", c.say(err))
	}
	if c.dead.Load() {
		return "", errors.New("the MCP server was stopped after an earlier call did not finish in time; it is not started again in this run")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer c.killWhenDone(ctx)() // runs before cancel
	result, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("the MCP server did not answer within %s and was stopped", timeout)
		}
		return "", fmt.Errorf("the MCP server failed the call: %s", c.say(err))
	}
	text := resultText(result)
	if result.IsError {
		return "", fmt.Errorf("the tool reported an error: %s", text)
	}
	return text, nil
}

// resultText joins the text of a result, escaped so control characters cannot reach the
// terminal or the model's formatting, and at most maxResultBytes long. Content that is not text is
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
	// Escaping makes a control character six bytes, so the cap is applied again after it; the
	// first cut only keeps a huge answer from being escaped whole.
	text := capout.TruncateBytes(strings.Join(parts, "\n"), maxResultBytes)
	return capout.TruncateBytes(capout.Escape(text, "\n\t"), maxResultBytes)
}

// dial makes the transport of a configured server: a child process on stdio, or streamable HTTP.
func dial(server config.MCPServer, dir string) (mcp.Transport, *execx.Service, error) {
	if server.URL != "" {
		client := &http.Client{Transport: cappedTransport{name: server.Name, next: http.DefaultTransport}}
		return &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1}, nil, nil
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
	return &mcp.IOTransport{Reader: service.Stdout, Writer: service.Stdin}, service, nil
}
