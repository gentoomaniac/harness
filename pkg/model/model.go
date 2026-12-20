// Package model talks to chat models. Callers see one message, tool and tool-call type and one
// Client interface; the clients (ollama, openai, replay) map them to their wire formats
// (design.md §6).
//
// A Client is bound to one model profile (endpoint, model name, context size). A Request says
// only what to ask, so a router that picks the profile per role can later hand out Clients
// without any caller changing (design.md §11, model roles).
package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Roles of a message.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Message is one turn of a conversation. The same shape is stored in model/<step>-<n>.json and
// in replay files.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content,omitempty"`
	// ToolCalls are the calls an assistant message asks for.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolCallID and ToolName say which call a tool message answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
}

// ToolCall is the model asking for a tool. ID is empty for servers that give none (Ollama).
type ToolCall struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// Arguments is a JSON object.
	Arguments json.RawMessage `json:"arguments"`
}

// ToolDef describes a tool the model may call.
type ToolDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Parameters is a JSON schema of the arguments object.
	Parameters json.RawMessage `json:"parameters"`
}

// Options are the sampling settings of a request. Temperature 0 and a fixed Seed make a call as
// repeatable as the server allows.
type Options struct {
	Temperature float64 `json:"temperature"`
	Seed        int     `json:"seed"`
}

// Request is one chat request: the conversation so far and the tools on offer.
type Request struct {
	Messages []Message `json:"messages"`
	Tools    []ToolDef `json:"tools,omitempty"`
	Options  Options   `json:"options"`
}

// Usage counts tokens.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

// Timings say where the time of one request went. Total is measured by the client; the others
// are reported by the server, when it does (Ollama), else zero.
type Timings struct {
	Total      time.Duration `json:"total_ns"`
	Load       time.Duration `json:"load_ns,omitempty"`
	PromptEval time.Duration `json:"prompt_eval_ns,omitempty"`
	Eval       time.Duration `json:"eval_ns,omitempty"`
}

// Response is the model's answer: an assistant message with usage and timings.
type Response struct {
	Message Message `json:"message"`
	Usage   Usage   `json:"usage"`
	Timings Timings `json:"timings"`
	// DoneReason is the server's reason for ending the answer (stop, length, ...), if it says.
	DoneReason string `json:"done_reason,omitempty"`
}

// Info identifies the model behind a Client, for the call records (R22).
type Info struct {
	API  string `json:"api"`
	Name string `json:"name"`
	// Digest identifies the exact weights, when the server tells.
	Digest string `json:"digest,omitempty"`
	// Template is the chat template the server applies, when it tells.
	Template string `json:"template,omitempty"`
}

// Client sends chat requests to one model.
type Client interface {
	Chat(ctx context.Context, req Request) (Response, error)
	// Describe says which model answers. It is best effort: a server that cannot say more than
	// the configured name returns just that.
	Describe(ctx context.Context) Info
}

// Profile says which model a Client talks to.
type Profile struct {
	API string
	// Endpoint is the server's base URL; for the replay API, the path of the replay file.
	Endpoint string
	Name     string
	// Context is the context window in tokens (Ollama's num_ctx).
	Context int
	// Timeout is the longest one request may take; zero means DefaultTimeout.
	Timeout time.Duration
	// MaxResponseBytes is the most the client reads from one answer; zero means
	// DefaultMaxResponseBytes.
	MaxResponseBytes int
	// RetryDelay is the wait before the first retry of a refused connection, doubled for each
	// further one; zero means DefaultRetryDelay.
	RetryDelay time.Duration
}

// The APIs a Profile may name.
const (
	APIOllama = "ollama"
	APIOpenAI = "openai"
	APIReplay = "replay"
)

// Defaults for the Profile fields left at zero.
const (
	DefaultTimeout          = 10 * time.Minute
	DefaultRetryDelay       = time.Second
	DefaultMaxResponseBytes = 8 << 20
)

// ErrModelNotFound is returned (wrapped) when the server does not know the model.
var ErrModelNotFound = errors.New("model not found")

// OfflineEnv is the environment variable that, set to 1, makes the ollama and openai clients
// refuse every request before any network I/O. The test runs set it, so no test can reach a
// real model by accident.
const OfflineEnv = "HARNESS_OFFLINE"

// ErrOffline is returned by a real model client while OfflineEnv is set. Replay is unaffected.
var ErrOffline = errors.New("model calls are disabled (HARNESS_OFFLINE=1)")

// ErrUnreachable is returned (wrapped) when no connection to the server could be made.
var ErrUnreachable = errors.New("model server not reachable")

// New returns the Client for a profile. It makes no connection: a run that never calls the
// model works without one, and an unreachable server shows at the first call.
func New(profile Profile) (Client, error) {
	switch profile.API {
	case APIOllama:
		return newOllama(profile), nil
	case APIOpenAI:
		return newOpenAI(profile), nil
	case APIReplay:
		return newReplayFile(profile.Endpoint), nil
	}
	return nil, fmt.Errorf("unknown model api %q", profile.API)
}
