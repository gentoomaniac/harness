package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/execx"
)

// serverEnv makes the test binary run as an MCP server on stdio (see TestMain).
const serverEnv = "MCPCLIENT_TEST_SERVER"

func TestMain(m *testing.M) {
	if os.Getenv(serverEnv) != "" {
		if err := testServer().Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type echoArgs struct {
	Text string `json:"text" jsonschema:"the text to echo"`
	N    int    `json:"n,omitempty"`
}

type noArgs struct{}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// testServer is the MCP server of these tests: a few tools that answer, fail, hang, flood and
// leave a child behind.
func testServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "Echo the text."}, func(_ context.Context, _ *mcp.CallToolRequest, in echoArgs) (*mcp.CallToolResult, any, error) {
		return text("echo: " + in.Text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "fail"}, func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
		return nil, nil, fmt.Errorf("the disk is on fire")
	})
	mcp.AddTool(server, &mcp.Tool{Name: "hang"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, any, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	mcp.AddTool(server, &mcp.Tool{Name: "flood"}, func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
		lines := make([]string, 200)
		for i := range lines {
			lines[i] = fmt.Sprintf("line %03d \x1b[31mred\x1b[0m", i)
		}
		return text(strings.Join(lines, "\n")), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "die"}, func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
		os.Exit(3)
		return nil, nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "freeze"}, func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
		// Answers, then stops the whole process, so it reads nothing from its stdin any more.
		time.AfterFunc(100*time.Millisecond, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGSTOP) })
		return text("frozen soon"), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "spawn"}, func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
		child := exec.Command("sleep", "60")
		if err := child.Start(); err != nil {
			return nil, nil, err
		}
		return text(strconv.Itoa(child.Process.Pid)), nil, nil
	})
	return server
}

// inMemoryManager serves testServer over the SDK's in-memory transport.
func inMemoryManager(t *testing.T, timeout time.Duration) *Manager {
	t.Helper()
	manager := New([]config.MCPServer{{Name: "docs", Command: "unused"}}, t.TempDir(), timeout)
	manager.dial = func(config.MCPServer, string) (mcp.Transport, *execx.Service, error) {
		serverSide, clientSide := mcp.NewInMemoryTransports()
		go func() { _ = testServer().Run(context.Background(), serverSide) }()
		return clientSide, nil, nil
	}
	t.Cleanup(manager.Close)
	return manager
}

// stdioManager runs testServer as a child process of the test binary.
func stdioManager(t *testing.T, timeout time.Duration) *Manager {
	t.Helper()
	server := config.MCPServer{Name: "docs", Command: os.Args[0], Env: map[string]string{serverEnv: "1"}}
	manager := New([]config.MCPServer{server}, t.TempDir(), timeout)
	t.Cleanup(manager.Close)
	return manager
}

func callTool(t *testing.T, manager *Manager, name, arguments string) (string, error) {
	t.Helper()
	offered, problems := manager.Tools(context.Background(), []string{name})
	if len(problems) > 0 || len(offered) != 1 {
		t.Fatalf("Tools(%s) = %d tools, problems %v", name, len(offered), problems)
	}
	return offered[0].Run(context.Background(), json.RawMessage(arguments))
}

func TestToolsOffersOnlyTheAllowedOnes(t *testing.T) {
	manager := inMemoryManager(t, 5*time.Second)
	offered, problems := manager.Tools(context.Background(), []string{"docs.echo"})
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	if len(offered) != 1 || offered[0].Def.Name != "docs__echo" || !offered[0].External {
		t.Fatalf("offered = %+v", offered)
	}
	if !strings.Contains(string(offered[0].Def.Parameters), `"text"`) {
		t.Errorf("the schema of the tool is not passed on: %s", offered[0].Def.Parameters)
	}
	if offered, _ := manager.Tools(context.Background(), nil); len(offered) != 0 {
		t.Errorf("a step without model_tools was offered %d tools", len(offered))
	}
}

func TestToolsTellsWhatIsMissingInsteadOfFailing(t *testing.T) {
	manager := inMemoryManager(t, 5*time.Second)
	offered, problems := manager.Tools(context.Background(), []string{"docs.nothing", "other.echo", "docs.echo"})
	if len(offered) != 1 || offered[0].Def.Name != "docs__echo" {
		t.Errorf("offered = %+v", offered)
	}
	if len(problems) != 2 || !strings.Contains(problems[0], "no such tool") || !strings.Contains(problems[1], "no such MCP server") {
		t.Errorf("problems = %q", problems)
	}
}

func TestToolsReportsAServerThatDoesNotStart(t *testing.T) {
	manager := New([]config.MCPServer{{Name: "docs", Command: "/nonexistent/server"}}, t.TempDir(), time.Second)
	offered, problems := manager.Tools(context.Background(), []string{"docs.echo"})
	if len(offered) != 0 || len(problems) != 1 || !strings.Contains(problems[0], "cannot be started") {
		t.Errorf("offered %v, problems %q", offered, problems)
	}
}

func TestCheckRefusesAnUnknownServer(t *testing.T) {
	manager := New([]config.MCPServer{{Name: "docs", Command: "x"}, {Name: "a.b", Command: "x"}}, "", time.Second)
	if err := manager.Check([]string{"docs.search", "a.b.tool"}); err != nil {
		t.Errorf("Check: %v", err)
	}
	if err := manager.Check([]string{"docs.search", "web.fetch"}); err == nil || !strings.Contains(err.Error(), "web.fetch") {
		t.Errorf("Check = %v, want an error naming web.fetch", err)
	}
	if err := manager.Check([]string{"docs"}); err == nil {
		t.Error("a name without a tool part was accepted")
	}
}

func TestCallRunsTheToolAndValidatesArguments(t *testing.T) {
	manager := inMemoryManager(t, 5*time.Second)
	got, err := callTool(t, manager, "docs.echo", `{"text":"hi"}`)
	if err != nil || got != "echo: hi" {
		t.Fatalf("call = %q, %v", got, err)
	}
	for _, bad := range []string{`{}`, `{"text":5}`, `{"text":"x","extra":1}`, `[1]`, `"x"`} {
		if _, err := callTool(t, manager, "docs.echo", bad); err == nil {
			t.Errorf("arguments %s were not refused", bad)
		}
	}
}

func TestCallTurnsServerFailuresIntoToolErrors(t *testing.T) {
	manager := inMemoryManager(t, 5*time.Second)
	if _, err := callTool(t, manager, "docs.fail", `{}`); err == nil || !strings.Contains(err.Error(), "the disk is on fire") {
		t.Errorf("a failing tool gave %v", err)
	}
}

func TestCallTimesOut(t *testing.T) {
	manager := inMemoryManager(t, 200*time.Millisecond)
	start := time.Now()
	_, err := callTool(t, manager, "docs.hang", `{}`)
	if err == nil || !strings.Contains(err.Error(), "did not answer within") {
		t.Errorf("a hanging tool gave %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("the call took %s", time.Since(start))
	}
}

func TestResultIsEscaped(t *testing.T) {
	manager := inMemoryManager(t, 5*time.Second)
	got, err := callTool(t, manager, "docs.flood", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(got, 0x1b) || !strings.Contains(got, `\u001b[31mred`) {
		t.Errorf("control characters were not escaped: %q", got[:80])
	}
}

func TestStdioServerEndToEnd(t *testing.T) {
	manager := stdioManager(t, 10*time.Second)
	got, err := callTool(t, manager, "docs.echo", `{"text":"over stdio"}`)
	if err != nil || got != "echo: over stdio" {
		t.Fatalf("call = %q, %v", got, err)
	}
}

func TestServerThatDiesIsAToolError(t *testing.T) {
	manager := stdioManager(t, 10*time.Second)
	if _, err := callTool(t, manager, "docs.die", `{}`); err == nil {
		t.Error("a server that exited mid-call gave no error")
	}
}

func TestCloseKillsWhatTheServerLeftBehind(t *testing.T) {
	manager := stdioManager(t, 10*time.Second)
	got, err := callTool(t, manager, "docs.spawn", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(got)
	if err != nil {
		t.Fatal(err)
	}
	if syscall.Kill(pid, 0) != nil {
		t.Fatalf("the server's child %d is not running", pid)
	}

	manager.Close()

	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("the server's child outlived Close")
	}
}

func TestStreamableHTTPServer(t *testing.T) {
	httpServer := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return testServer() }, nil))
	defer httpServer.Close()
	manager := New([]config.MCPServer{{Name: "docs", URL: httpServer.URL}}, t.TempDir(), 5*time.Second)
	defer manager.Close()
	got, err := callTool(t, manager, "docs.echo", `{"text":"over http"}`)
	if err != nil || got != "echo: over http" {
		t.Fatalf("call = %q, %v", got, err)
	}
}

func TestCallToAServerThatStoppedReadingDoesNotBlockForever(t *testing.T) {
	manager := stdioManager(t, time.Second)
	if _, err := callTool(t, manager, "docs.freeze", `{}`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	// Much more than a pipe holds: the SDK's write blocks until the server reads, which it never will.
	start := time.Now()
	_, err := callTool(t, manager, "docs.echo", `{"text":"`+strings.Repeat("x", 4<<20)+`"}`)
	if err == nil || !strings.Contains(err.Error(), "did not answer within") {
		t.Fatalf("the call gave %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("the call took %s", time.Since(start))
	}
	started := time.Now()
	if _, err := callTool(t, manager, "docs.echo", `{"text":"again"}`); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Errorf("a call after the kill gave %v, want a fast refusal", err)
	}
	if time.Since(started) > time.Second {
		t.Errorf("the second call took %s", time.Since(started))
	}
}

// catalogManager serves a server that lists tools named t000, t001, ... as many as asked, with
// pageSize tools per page, and one tool of each kind that is too big.
func catalogManager(t *testing.T, count, pageSize int, extra ...*mcp.Tool) *Manager {
	t.Helper()
	return catalogManagerFor(t, config.MCPServer{Name: "docs", Command: "unused"}, count, pageSize, extra...)
}

func catalogManagerFor(t *testing.T, server config.MCPServer, count, pageSize int, extra ...*mcp.Tool) *Manager {
	t.Helper()
	manager := New([]config.MCPServer{server}, t.TempDir(), 5*time.Second)
	manager.dial = func(config.MCPServer, string) (mcp.Transport, *execx.Service, error) {
		server := mcp.NewServer(&mcp.Implementation{Name: "catalog", Version: "1"}, &mcp.ServerOptions{PageSize: pageSize})
		handler := func(context.Context, *mcp.CallToolRequest, noArgs) (*mcp.CallToolResult, any, error) {
			return text("ok"), nil, nil
		}
		for i := 0; i < count; i++ {
			mcp.AddTool(server, &mcp.Tool{Name: fmt.Sprintf("t%03d", i)}, handler)
		}
		for _, tool := range extra {
			mcp.AddTool(server, tool, handler)
		}
		serverSide, clientSide := mcp.NewInMemoryTransports()
		go func() { _ = server.Run(context.Background(), serverSide) }()
		return clientSide, nil, nil
	}
	t.Cleanup(manager.Close)
	return manager
}

func TestCatalogLimitsCountPagesAndSizes(t *testing.T) {
	hugeSchema := map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"description": strings.Repeat("d", maxSchemaBytes)}}}
	t.Run("too many tools", func(t *testing.T) {
		manager := catalogManager(t, maxToolsPerServer+10, 1000)
		offered, problems := manager.Tools(context.Background(), []string{"docs.t000", "docs.t255", "docs.t256"})
		if len(offered) != 2 || len(problems) != 2 || !strings.Contains(problems[0], "more than 256 tools") || !strings.Contains(problems[1], "no such tool") {
			t.Errorf("offered %d, problems %v", len(offered), problems)
		}
	})
	t.Run("too many pages", func(t *testing.T) {
		manager := catalogManager(t, maxToolPages+4, 1)
		offered, problems := manager.Tools(context.Background(), []string{"docs.t000", "docs.t020"})
		if len(offered) != 1 || len(problems) < 1 || !strings.Contains(problems[0], "pages of tools") {
			t.Errorf("offered %d, problems %v", len(offered), problems)
		}
	})
	t.Run("too big a schema", func(t *testing.T) {
		manager := catalogManager(t, 1, 1000, &mcp.Tool{Name: "big_schema", InputSchema: hugeSchema})
		offered, problems := manager.Tools(context.Background(), []string{"docs.t000", "docs.big_schema"})
		if len(offered) != 1 || len(problems) != 2 || !strings.Contains(strings.Join(problems, "\n"), "input schema is") {
			t.Errorf("offered %d, problems %v", len(offered), problems)
		}
	})
	// The server comes from the owner's config, so a long description is cut, not a reason to
	// lose the tool.
	t.Run("too long a description", func(t *testing.T) {
		manager := catalogManager(t, 1, 1000, &mcp.Tool{Name: "long", Description: strings.Repeat("d", 3*maxDescription)})
		offered, problems := manager.Tools(context.Background(), []string{"docs.long"})
		if len(problems) != 0 || len(offered) != 1 {
			t.Fatalf("offered %d, problems %v", len(offered), problems)
		}
		if description := offered[0].Def.Description; len([]rune(description)) != maxDescription || !strings.HasSuffix(description, "...") {
			t.Errorf("description is %d characters and ends %q", len([]rune(description)), description[len(description)-5:])
		}
	})
}

func TestCatalogWarningsDoNotShowTheServerURL(t *testing.T) {
	secretURL := "http://host.example/secret-path?token=hunter2"
	// A name that is too long is a catalog warning that quotes what the server sent.
	tool := &mcp.Tool{Name: secretURL + strings.Repeat("x", maxToolNameBytes)}
	manager := catalogManagerFor(t, config.MCPServer{Name: "docs", URL: secretURL}, 1, 1000, tool)
	_, problems := manager.Tools(context.Background(), []string{"docs.t000"})
	if len(problems) != 1 || !strings.Contains(problems[0], "<url of docs>") {
		t.Fatalf("problems = %v", problems)
	}
	for _, secret := range []string{"hunter2", "secret-path"} {
		if strings.Contains(problems[0], secret) {
			t.Errorf("the warning shows %q: %s", secret, problems[0])
		}
	}
}

// The list of tools a server offers is its text too: a tool named after the configured URL must
// not bring the URL into the warning for a tool it lacks.
func TestMissingToolWarningDoesNotShowTheServerURL(t *testing.T) {
	secretURL := "http://host.example/secret-path?token=hunter2"
	manager := catalogManagerFor(t, config.MCPServer{Name: "docs", URL: secretURL}, 0, 1000, &mcp.Tool{Name: secretURL})
	_, problems := manager.Tools(context.Background(), []string{"docs.absent"})
	if len(problems) != 1 || !strings.Contains(problems[0], "no such tool") {
		t.Fatalf("problems = %v", problems)
	}
	for _, secret := range []string{"hunter2", "secret-path"} {
		if strings.Contains(problems[0], secret) {
			t.Errorf("the warning shows %q: %s", secret, problems[0])
		}
	}
}

func TestErrorsNameTheServerNotItsURL(t *testing.T) {
	httpServer := httptest.NewServer(http.NotFoundHandler())
	address := httpServer.URL
	httpServer.Close() // nobody listens: the transport's error carries the URL
	manager := New([]config.MCPServer{{Name: "docs", URL: address + "/secret-path?token=hunter2"}}, t.TempDir(), 5*time.Second)
	defer manager.Close()
	_, problems := manager.Tools(context.Background(), []string{"docs.echo"})
	if len(problems) != 1 || !strings.Contains(problems[0], "docs") {
		t.Fatalf("problems = %v", problems)
	}
	for _, secret := range []string{"hunter2", "secret-path", address} {
		if strings.Contains(problems[0], secret) {
			t.Errorf("the problem shows %q: %s", secret, problems[0])
		}
	}
}

func TestErrorTextFromAServerIsEscapedAndCapped(t *testing.T) {
	say := errorSayer(config.MCPServer{Name: "docs"})
	got := say(fmt.Errorf("bad \x1b[31m%s", strings.Repeat("x", 5000)))
	if strings.ContainsRune(got, 0x1b) || len([]rune(got)) > maxErrorRunes {
		t.Errorf("error text = %q", got)
	}
}

func TestModelNamesFitWhatTheAPIsAccept(t *testing.T) {
	for server, want := range map[string]string{
		"docs.echo":                        "docs__echo",
		"my.server.get page":               "my__server_get_page",
		"docs.sch\u00e4rf\u202e":           "docs__sch_rf_",
		"docs." + strings.Repeat("x", 100): "docs__" + strings.Repeat("x", 100),
	} {
		name, tool, _ := strings.Cut(server, ".")
		if got := modelName(name, tool); got != want {
			t.Errorf("modelName(%q, %q) = %q, want %q", name, tool, got, want)
		}
	}
}

func TestCheckRefusesNamesThatCannotBeOfferedToTheModel(t *testing.T) {
	servers := []config.MCPServer{{Name: "a", Command: "x"}, {Name: "a_b", Command: "x"}, {Name: "a.b", Command: "x"}, {Name: "docs", Command: "x"}}
	manager := New(servers, t.TempDir(), time.Second)
	if err := manager.Check([]string{"docs.get.page", "a.b.c"}); err != nil {
		t.Errorf("fine names: %v", err)
	}
	if err := manager.Check([]string{"a_b.c", "a.b.c"}); err == nil || !strings.Contains(err.Error(), "both become") {
		t.Errorf("a collision: %v", err)
	}
	if err := manager.Check([]string{"docs." + strings.Repeat("x", 60)}); err == nil || !strings.Contains(err.Error(), "64") {
		t.Errorf("a name that is too long: %v", err)
	}
}

func TestResultTextIsCappedAfterEscaping(t *testing.T) {
	got := resultText(text(strings.Repeat("\x1b", maxResultBytes)))
	if len(got) > maxResultBytes || strings.ContainsRune(got, 0x1b) {
		t.Errorf("escaped result is %d bytes (cap %d)", len(got), maxResultBytes)
	}
}

func TestConvertedToolsAreKeptPerConnection(t *testing.T) {
	manager := inMemoryManager(t, 5*time.Second)
	for range 3 {
		if offered, problems := manager.Tools(context.Background(), []string{"docs.echo"}); len(offered) != 1 || len(problems) != 0 {
			t.Fatalf("offered %d, problems %v", len(offered), problems)
		}
	}
	if conn := manager.conns["docs"]; len(conn.made) != 1 {
		t.Errorf("the connection kept %d converted tools, want 1", len(conn.made))
	}
}

// Go prints a URL in several forms in its errors: as given, with the password masked, without
// the query. None may be left.
func TestErrorSayerReplacesEveryFormOfTheURL(t *testing.T) {
	configured := "https://alice:s3cr3t@example.com:8443/tenant-7f3a/mcp?token=hunter2"
	say := errorSayer(config.MCPServer{Name: "docs", URL: configured})
	parsed, _ := url.Parse(configured)
	withoutQuery := *parsed
	withoutQuery.RawQuery = ""
	for name, err := range map[string]error{
		"as configured":       fmt.Errorf("dial %s failed", configured),
		"password masked":     fmt.Errorf("dial %s failed", parsed.Redacted()),
		"without the query":   fmt.Errorf("dial %s failed", withoutQuery.String()),
		"host and path":       fmt.Errorf("dial example.com:8443/tenant-7f3a/mcp failed"),
		"a wrapped url.Error": fmt.Errorf("transport: %w", &url.Error{Op: "Post", URL: parsed.Redacted(), Err: errors.New("connection refused")}),
	} {
		got := say(err)
		for _, secret := range []string{"s3cr3t", "xxxxx", "hunter2", "tenant-7f3a", "alice"} {
			if strings.Contains(got, secret) {
				t.Errorf("%s: the text shows %q: %s", name, secret, got)
			}
		}
		if !strings.Contains(got, "<url of docs>") {
			t.Errorf("%s: the text does not name the server: %s", name, got)
		}
	}
	if got := say(&url.Error{Op: "Post", URL: configured, Err: errors.New("connection refused")}); !strings.Contains(got, "connection refused") {
		t.Errorf("the cause is lost: %s", got)
	}
}
