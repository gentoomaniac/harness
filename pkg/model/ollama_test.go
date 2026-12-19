package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fastRetries keeps the tests that provoke retries quick.
const fastRetries = time.Millisecond

func ollamaProfile(url string) Profile {
	return Profile{API: APIOllama, Endpoint: url, Name: "test-model", Context: 4096, RetryDelay: fastRetries}
}

func finishStepTool() ToolDef {
	return ToolDef{Name: "finish_step", Description: "end the step", Parameters: json.RawMessage(`{"type":"object"}`)}
}

func TestOllamaToolCallAnswer(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" || r.Method != http.MethodPost {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"model":"test-model","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"finish_step","arguments":{"step_id":"a","decision":"retry"}}}]},
			"done":true,"done_reason":"stop","total_duration":900,"load_duration":100,"prompt_eval_count":120,"prompt_eval_duration":300,"eval_count":15,"eval_duration":400}`))
	}))
	defer server.Close()

	client, err := New(ollamaProfile(server.URL + "/"))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Chat(context.Background(), Request{
		Messages: []Message{
			{Role: RoleSystem, Content: "sys"},
			{Role: RoleUser, Content: "go"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{{Name: "read_excerpt", Arguments: json.RawMessage(`{"file":"x"}`)}}},
			{Role: RoleTool, Content: "text", ToolName: "read_excerpt"},
		},
		Tools:   []ToolDef{finishStepTool()},
		Options: Options{Temperature: 0.5, Seed: 3},
	})
	if err != nil {
		t.Fatal(err)
	}

	call := response.Message.ToolCalls[0]
	if call.Name != "finish_step" || string(call.Arguments) != `{"step_id":"a","decision":"retry"}` {
		t.Errorf("tool call = %+v", call)
	}
	if response.Usage != (Usage{PromptTokens: 120, CompletionTokens: 15}) || response.DoneReason != "stop" {
		t.Errorf("usage = %+v, done_reason %q", response.Usage, response.DoneReason)
	}
	if response.Timings.Load != 100 || response.Timings.PromptEval != 300 || response.Timings.Eval != 400 || response.Timings.Total <= 0 {
		t.Errorf("timings = %+v", response.Timings)
	}

	if got["model"] != "test-model" || got["stream"] != false {
		t.Errorf("model/stream = %v/%v", got["model"], got["stream"])
	}
	options := got["options"].(map[string]any)
	if options["num_ctx"] != 4096.0 || options["temperature"] != 0.5 || options["seed"] != 3.0 {
		t.Errorf("options = %v", options)
	}
	tools := got["tools"].([]any)
	if function := tools[0].(map[string]any)["function"].(map[string]any); tools[0].(map[string]any)["type"] != "function" || function["name"] != "finish_step" {
		t.Errorf("tools = %v", tools)
	}
	messages := got["messages"].([]any)
	assistant := messages[2].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if assistant["name"] != "read_excerpt" || assistant["arguments"].(map[string]any)["file"] != "x" {
		t.Errorf("assistant tool call on the wire = %v", assistant)
	}
	if messages[3].(map[string]any)["tool_name"] != "read_excerpt" {
		t.Errorf("tool message = %v", messages[3])
	}
}

func TestOllamaTextOnlyAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"I will continue next time"},"done":true}`))
	}))
	defer server.Close()
	client, _ := New(ollamaProfile(server.URL))
	response, err := client.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Message.Content != "I will continue next time" || len(response.Message.ToolCalls) != 0 {
		t.Errorf("message = %+v", response.Message)
	}
}

func TestOllamaErrors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantIs  error
		wantMsg string
	}{
		{"model not found", http.StatusNotFound, `{"error":"model 'test-model' not found"}`, ErrModelNotFound, "never pulls"},
		{"server error", http.StatusInternalServerError, `{"error":"out of memory"}`, nil, "answered 500: out of memory"},
		{"not json", http.StatusBadGateway, "<html>bad gateway</html>", nil, "answered 502: <html>bad gateway</html>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			client, _ := New(ollamaProfile(server.URL))
			_, err := client.Chat(context.Background(), Request{})
			if err == nil || !strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantMsg)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("error = %v, want %v", err, tt.wantIs)
			}
			if requests.Load() != 1 {
				t.Errorf("%d requests: an answer from the server is never retried", requests.Load())
			}
		})
	}
}

func TestOllamaRetriesOnlyRefusedConnections(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close() // nothing listens there any more

	client, _ := New(ollamaProfile(url))
	started := time.Now()
	_, err := client.Chat(context.Background(), Request{})
	if !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), url) || !strings.Contains(err.Error(), "3 tries") {
		t.Fatalf("error = %v", err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Errorf("took %s: the retries must be bounded by RetryDelay", took)
	}
}

func TestOllamaStopsRetryingWhenCancelled(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	profile := ollamaProfile(url)
	profile.RetryDelay = time.Hour
	client, _ := New(profile)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := client.Chat(ctx, Request{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want the context's", err)
	}
}

func TestOllamaTimeoutIsNotRetried(t *testing.T) {
	var requests atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
		<-release
	}))
	defer server.Close()
	defer close(release)
	profile := ollamaProfile(server.URL)
	profile.Timeout = 50 * time.Millisecond
	client, _ := New(profile)
	if _, err := client.Chat(context.Background(), Request{}); err == nil {
		t.Fatal("no error")
	}
	if requests.Load() != 1 {
		t.Errorf("%d requests, want 1", requests.Load())
	}
}

func TestOllamaDescribe(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"other","digest":"x"},{"name":"test-model","model":"test-model","digest":"sha256:abc"}]}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"template":"{{ .Prompt }}"}`))
		}
	}))
	defer server.Close()
	client, _ := New(ollamaProfile(server.URL))

	want := Info{API: APIOllama, Name: "test-model", Digest: "sha256:abc", Template: "{{ .Prompt }}"}
	if got := client.Describe(context.Background()); got != want {
		t.Errorf("Describe = %+v, want %+v", got, want)
	}
	client.Describe(context.Background())
	if calls.Load() != 2 {
		t.Errorf("%d requests: Describe must ask once", calls.Load())
	}
}

func TestOllamaDescribeWithoutServerStillNamesTheModel(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	client, _ := New(ollamaProfile(url))
	if got := client.Describe(context.Background()); got.Name != "test-model" || got.Digest != "" {
		t.Errorf("Describe = %+v", got)
	}
}
