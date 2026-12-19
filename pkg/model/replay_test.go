package model

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Opening a FIFO for reading blocks until a writer comes; the replay file must be refused at once.
func TestReplayFileThatIsAFIFOIsRefusedWithoutBlocking(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "replay.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := New(Profile{API: APIReplay, Endpoint: fifo})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := client.Chat(context.Background(), Request{})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("error = %v, want a refusal as not a regular file", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("opening the FIFO blocked")
	}
}

func TestReplayPlaysResponsesInOrderAndKeepsRequests(t *testing.T) {
	replay := NewReplay(TextResponse("one"), ToolResponse("finish_step", `{"step_id":"a"}`))
	ctx := context.Background()

	first, err := replay.Chat(ctx, Request{Messages: []Message{{Role: RoleUser, Content: "q1"}}})
	if err != nil || first.Message.Content != "one" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	second, err := replay.Chat(ctx, Request{})
	if err != nil || second.Message.ToolCalls[0].Name != "finish_step" {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if _, err := replay.Chat(ctx, Request{}); !errors.Is(err, ErrReplayExhausted) {
		t.Errorf("third request: %v, want ErrReplayExhausted", err)
	}
	if requests := replay.Requests(); len(requests) != 3 || requests[0].Messages[0].Content != "q1" {
		t.Errorf("requests = %+v", requests)
	}
}

func TestLoadReplayReadsAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay.json")
	content := `{"responses": [{"message": {"role": "assistant", "tool_calls": [{"name": "finish_step", "arguments": {"decision": "retry"}}]}}]}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	client, err := New(Profile{API: APIReplay, Endpoint: path})
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Chat(context.Background(), Request{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(response.Message.ToolCalls[0].Arguments); got != `{"decision": "retry"}` {
		t.Errorf("arguments = %s", got)
	}
}

func TestReplayFileIsNotReadBeforeTheFirstRequest(t *testing.T) {
	client, err := New(Profile{API: APIReplay, Endpoint: filepath.Join(t.TempDir(), "missing.json")})
	if err != nil {
		t.Fatalf("a missing replay file must not fail New: %v", err)
	}
	if _, err := client.Chat(context.Background(), Request{}); err == nil || !strings.Contains(err.Error(), "replay file") {
		t.Errorf("first request: %v", err)
	}
}

func TestReplayFileIsRefusedWhenBad(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := write("good.json", `{"responses": []}`)
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, path string }{
		{"an unknown key", write("unknown.json", `{"answers": []}`)},
		{"a symlink", link},
		{"a directory", dir},
		{"a file over the limit", write("large.json", `{"responses": [], "pad": "`+strings.Repeat("x", maxReplayBytes)+`"}`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := New(Profile{API: APIReplay, Endpoint: tt.path})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Chat(context.Background(), Request{}); err == nil || errors.Is(err, ErrReplayExhausted) {
				t.Errorf("error = %v, want the file to be refused", err)
			}
		})
	}
}

func TestNewRefusesAnUnknownAPI(t *testing.T) {
	if _, err := New(Profile{API: "carrier-pigeon"}); err == nil {
		t.Error("unknown api accepted")
	}
}
