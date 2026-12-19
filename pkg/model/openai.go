package model

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// openAI talks to an OpenAI-compatible server: POST /v1/chat/completions with tools. The API has
// no context-size option, so Profile.Context is not sent.
type openAI struct {
	*transport
}

func newOpenAI(profile Profile) *openAI {
	return &openAI{transport: newTransport(profile)}
}

type openAIToolCall struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
		// Arguments is a JSON object encoded as a string.
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type openAIRequest struct {
	Model       string          `json:"model"`
	Messages    []openAIMessage `json:"messages"`
	Tools       []wireTool      `json:"tools,omitempty"`
	Temperature float64         `json:"temperature"`
	Seed        int             `json:"seed"`
	Stream      bool            `json:"stream"`
}

type openAIResponse struct {
	Choices []struct {
		Message      openAIMessage `json:"message"`
		FinishReason string        `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// Chat sends the conversation to /v1/chat/completions.
func (o *openAI) Chat(ctx context.Context, req Request) (Response, error) {
	wire := openAIRequest{
		Model: o.profile.Name, Tools: wireTools(req.Tools),
		Temperature: req.Options.Temperature, Seed: req.Options.Seed,
	}
	for _, message := range req.Messages {
		wire.Messages = append(wire.Messages, toOpenAIMessage(message))
	}

	started := time.Now()
	var answer openAIResponse
	if err := o.post(ctx, "/v1/chat/completions", wire, &answer); err != nil {
		return Response{}, err
	}
	if len(answer.Choices) == 0 {
		return Response{}, errors.New("the model server answered without a choice")
	}
	choice := answer.Choices[0]
	response := Response{
		Message:    Message{Role: RoleAssistant, Content: choice.Message.Content},
		Usage:      Usage{PromptTokens: answer.Usage.PromptTokens, CompletionTokens: answer.Usage.CompletionTokens},
		Timings:    Timings{Total: time.Since(started)},
		DoneReason: choice.FinishReason,
	}
	for _, call := range choice.Message.ToolCalls {
		response.Message.ToolCalls = append(response.Message.ToolCalls, ToolCall{
			ID: call.ID, Name: call.Function.Name, Arguments: objectOrEmpty(json.RawMessage(call.Function.Arguments)),
		})
	}
	return response, nil
}

func toOpenAIMessage(message Message) openAIMessage {
	wire := openAIMessage{Role: message.Role, Content: message.Content, ToolCallID: message.ToolCallID}
	for _, call := range message.ToolCalls {
		wireCall := openAIToolCall{ID: call.ID, Type: "function"}
		wireCall.Function.Name = call.Name
		wireCall.Function.Arguments = string(objectOrEmpty(call.Arguments))
		wire.ToolCalls = append(wire.ToolCalls, wireCall)
	}
	return wire
}

// Describe names the configured model: the API says nothing more about it.
func (o *openAI) Describe(context.Context) Info {
	return Info{API: APIOpenAI, Name: o.profile.Name}
}
