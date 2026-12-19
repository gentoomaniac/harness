package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func openAIProfile(url string) Profile {
	return Profile{API: APIOpenAI, Endpoint: url, Name: "test-model", Context: 4096, RetryDelay: fastRetries}
}

func TestOpenAIToolCallAnswer(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"finish_step","arguments":"{\"decision\":\"fix\",\"fix_id\":\"x\"}"}}]},"finish_reason":"tool_calls"}],
			"usage":{"prompt_tokens":80,"completion_tokens":9}}`))
	}))
	defer server.Close()

	client, err := New(openAIProfile(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Chat(context.Background(), Request{
		Messages: []Message{
			{Role: RoleUser, Content: "go"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_0", Name: "read_excerpt", Arguments: json.RawMessage(`{"file":"x"}`)}}},
			{Role: RoleTool, Content: "text", ToolCallID: "call_0"},
		},
		Tools:   []ToolDef{finishStepTool()},
		Options: Options{Temperature: 0.1, Seed: 5},
	})
	if err != nil {
		t.Fatal(err)
	}

	call := response.Message.ToolCalls[0]
	if call.ID != "call_1" || call.Name != "finish_step" || string(call.Arguments) != `{"decision":"fix","fix_id":"x"}` {
		t.Errorf("tool call = %+v", call)
	}
	if response.Usage != (Usage{PromptTokens: 80, CompletionTokens: 9}) || response.DoneReason != "tool_calls" {
		t.Errorf("usage = %+v, done_reason %q", response.Usage, response.DoneReason)
	}

	if got["model"] != "test-model" || got["temperature"] != 0.1 || got["seed"] != 5.0 {
		t.Errorf("request = %v", got)
	}
	messages := got["messages"].([]any)
	wireCall := messages[1].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if wireCall["id"] != "call_0" || wireCall["type"] != "function" || wireCall["function"].(map[string]any)["arguments"] != `{"file":"x"}` {
		t.Errorf("assistant tool call on the wire = %v", wireCall)
	}
	if messages[2].(map[string]any)["tool_call_id"] != "call_0" {
		t.Errorf("tool message = %v", messages[2])
	}
}

func TestOpenAITextOnlyAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"later"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	client, _ := New(openAIProfile(server.URL))
	response, err := client.Chat(context.Background(), Request{})
	if err != nil {
		t.Fatal(err)
	}
	if response.Message.Content != "later" || len(response.Message.ToolCalls) != 0 {
		t.Errorf("message = %+v", response.Message)
	}
}

func TestOpenAIErrors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantIs  error
		wantMsg string
	}{
		{"model not found", http.StatusNotFound, `{"error":{"message":"The model 'test-model' does not exist or was not found","type":"invalid_request_error"}}`, ErrModelNotFound, "test-model"},
		{"rate limit", http.StatusTooManyRequests, `{"error":{"message":"slow down"}}`, nil, "answered 429: slow down"},
		{"no choice", http.StatusOK, `{"choices":[]}`, nil, "without a choice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			client, _ := New(openAIProfile(server.URL))
			_, err := client.Chat(context.Background(), Request{})
			if err == nil || !strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantMsg)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("error = %v, want %v", err, tt.wantIs)
			}
		})
	}
}

func TestOpenAIUnreachable(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	client, _ := New(openAIProfile(url))
	if _, err := client.Chat(context.Background(), Request{}); !errors.Is(err, ErrUnreachable) {
		t.Errorf("error = %v", err)
	}
}
