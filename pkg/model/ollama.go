package model

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// describeTimeout bounds the best-effort questions about the model.
const describeTimeout = 5 * time.Second

// ollama talks to Ollama's native chat API: POST /api/chat with tools and stream:false.
type ollama struct {
	*transport
	describeOnce sync.Once
	info         Info
}

func newOllama(profile Profile) *ollama {
	return &ollama{transport: newTransport(profile)}
}

type ollamaToolCall struct {
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ollamaMessage struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
}

type ollamaRequest struct {
	Model    string          `json:"model"`
	Messages []ollamaMessage `json:"messages"`
	Tools    []wireTool      `json:"tools,omitempty"`
	Stream   bool            `json:"stream"`
	Options  struct {
		NumCtx      int     `json:"num_ctx"`
		Temperature float64 `json:"temperature"`
		Seed        int     `json:"seed"`
	} `json:"options"`
}

// ollamaResponse holds the durations in nanoseconds, as Ollama reports them.
type ollamaResponse struct {
	Message            ollamaMessage `json:"message"`
	DoneReason         string        `json:"done_reason"`
	TotalDuration      int64         `json:"total_duration"`
	LoadDuration       int64         `json:"load_duration"`
	PromptEvalCount    int           `json:"prompt_eval_count"`
	PromptEvalDuration int64         `json:"prompt_eval_duration"`
	EvalCount          int           `json:"eval_count"`
	EvalDuration       int64         `json:"eval_duration"`
}

// Chat sends the conversation to /api/chat.
func (o *ollama) Chat(ctx context.Context, req Request) (Response, error) {
	wire := ollamaRequest{Model: o.profile.Name, Tools: wireTools(req.Tools)}
	wire.Options.NumCtx = o.profile.Context
	wire.Options.Temperature = req.Options.Temperature
	wire.Options.Seed = req.Options.Seed
	for _, message := range req.Messages {
		wire.Messages = append(wire.Messages, toOllamaMessage(message))
	}

	started := time.Now()
	var answer ollamaResponse
	if err := o.post(ctx, "/api/chat", wire, &answer); err != nil {
		return Response{}, err
	}
	response := Response{
		Message:    Message{Role: RoleAssistant, Content: answer.Message.Content},
		Usage:      Usage{PromptTokens: answer.PromptEvalCount, CompletionTokens: answer.EvalCount},
		Timings:    Timings{Total: time.Since(started), Load: time.Duration(answer.LoadDuration), PromptEval: time.Duration(answer.PromptEvalDuration), Eval: time.Duration(answer.EvalDuration)},
		DoneReason: answer.DoneReason,
	}
	for _, call := range answer.Message.ToolCalls {
		response.Message.ToolCalls = append(response.Message.ToolCalls, ToolCall{Name: call.Function.Name, Arguments: objectOrEmpty(call.Function.Arguments)})
	}
	return response, nil
}

func toOllamaMessage(message Message) ollamaMessage {
	wire := ollamaMessage{Role: message.Role, Content: message.Content, ToolName: message.ToolName}
	for _, call := range message.ToolCalls {
		var wireCall ollamaToolCall
		wireCall.Function.Name = call.Name
		wireCall.Function.Arguments = objectOrEmpty(call.Arguments)
		wire.ToolCalls = append(wire.ToolCalls, wireCall)
	}
	return wire
}

// Describe asks /api/tags for the digest and /api/show for the chat template of the model. It
// asks once; what the server does not tell stays empty.
func (o *ollama) Describe(ctx context.Context) Info {
	o.describeOnce.Do(func() {
		o.info = Info{API: APIOllama, Name: o.profile.Name}
		ctx, cancel := context.WithTimeout(ctx, describeTimeout)
		defer cancel()

		var tags struct {
			Models []struct {
				Name   string `json:"name"`
				Model  string `json:"model"`
				Digest string `json:"digest"`
			} `json:"models"`
		}
		if o.get(ctx, "/api/tags", &tags) == nil {
			for _, listed := range tags.Models {
				if listed.Name == o.profile.Name || listed.Model == o.profile.Name {
					o.info.Digest = listed.Digest
				}
			}
		}
		var shown struct {
			Template string `json:"template"`
		}
		if o.post(ctx, "/api/show", map[string]string{"model": o.profile.Name}, &shown) == nil {
			o.info.Template = shown.Template
		}
	})
	return o.info
}
