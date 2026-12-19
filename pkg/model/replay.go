package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
)

// Replay is a Client that plays back recorded responses in order, and remembers the requests it
// got. All tests use it; so do examples that must run without a model server.
//
// A replay file is JSON: {"responses": [<Response>, ...]}, with Response as in model/*.json
// (only message is needed).
type Replay struct {
	mu sync.Mutex
	// path is the replay file that is not read yet.
	path      string
	responses []Response
	requests  []Request
}

// ErrReplayExhausted is returned (wrapped) when a Replay is asked for more responses than it holds.
var ErrReplayExhausted = errors.New("replay has no more responses")

// maxReplayBytes is the largest replay file the harness reads.
const maxReplayBytes = 16 << 20

// NewReplay returns a Replay that answers with responses, one per request.
func NewReplay(responses ...Response) *Replay {
	return &Replay{responses: responses}
}

// newReplayFile returns a Replay that reads its file at the first request: a dry run, or a run
// that never calls the model, does not need the file.
func newReplayFile(path string) *Replay {
	return &Replay{path: path}
}

// load reads the replay file; the caller holds the lock. The file must be a regular file, not a
// link: its content is played to the harness as the model's answers. O_NONBLOCK keeps a FIFO
// from blocking the open; the type check then refuses it, and a regular file is not affected.
func (r *Replay) load() error {
	file, err := os.OpenFile(r.path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("replay file: %w", err)
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("replay file %s is not a regular file", r.path)
	}
	content, err := io.ReadAll(io.LimitReader(file, maxReplayBytes+1))
	if err != nil {
		return fmt.Errorf("replay file: %w", err)
	}
	if len(content) > maxReplayBytes {
		return fmt.Errorf("replay file %s is larger than %d bytes", r.path, maxReplayBytes)
	}
	var parsed struct {
		Responses []Response `json:"responses"`
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&parsed); err != nil {
		return fmt.Errorf("replay file %s: %w", r.path, err)
	}
	r.responses, r.path = parsed.Responses, ""
	return nil
}

// Chat records the request and returns the next response.
func (r *Replay) Chat(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.path != "" {
		if err := r.load(); err != nil {
			return Response{}, err
		}
	}
	r.requests = append(r.requests, req)
	if len(r.responses) == 0 {
		return Response{}, fmt.Errorf("request %d: %w", len(r.requests), ErrReplayExhausted)
	}
	response := r.responses[0]
	r.responses = r.responses[1:]
	return response, nil
}

// Describe names the replay as the model.
func (r *Replay) Describe(context.Context) Info {
	return Info{API: APIReplay, Name: APIReplay}
}

// TextResponse is a response with a text answer and no tool call.
func TextResponse(text string) Response {
	return Response{Message: Message{Role: RoleAssistant, Content: text}}
}

// ToolResponse is a response that calls one tool; arguments is a JSON object.
func ToolResponse(name, arguments string) Response {
	call := ToolCall{Name: name, Arguments: json.RawMessage(arguments)}
	return Response{Message: Message{Role: RoleAssistant, ToolCalls: []ToolCall{call}}}
}

// Requests returns the requests received so far.
func (r *Replay) Requests() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Request(nil), r.requests...)
}
