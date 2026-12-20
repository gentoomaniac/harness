// Package agent makes one model call: a fresh conversation with a role prompt, a tool loop that
// ends when the model calls finish_step with valid arguments, nudges for a model that does not,
// and a record of the whole conversation in the run folder (design.md §6, R2, R5-R7).
//
// The agent never decides anything about the run. It returns what the model said (or why it
// did not say it) and the engine acts on it.
package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/tools"
)

// Limits bound one call (R6, R8, R5): they come from the config's [limits].
type Limits struct {
	// Nudges is how often a model that does not call finish_step is reminded; the next miss ends the call.
	Nudges int
	// ToolRounds is how many answers with tool calls (other than finish_step) a call may take.
	ToolRounds int
	// ToolCallsPerResponse and ToolCalls cap the tool calls (other than finish_step) of one
	// answer and of the whole call; a call beyond the first is not run.
	ToolCallsPerResponse, ToolCalls int
	// Timeout is the longest a whole call may take, tool rounds and nudges included. Zero means
	// no limit.
	Timeout time.Duration
	// OutputLines and OutputBytes cap every tool result.
	OutputLines, OutputBytes int
}

// Parts of the first message: the longest title and result line it takes from a step, the
// heading of the output, the marker capout may put before a cut output, and the least output
// worth sending.
const (
	maxLineRunes   = 300
	outputHeading  = "\nOutput:\n"
	capMarkerBytes = 128
	minOutputBytes = 256
)

// maxPromptBytes caps the first message: the model's context is small, and what command output
// brings in is not under the harness's control.
const maxPromptBytes = 8 << 10

// Agent runs model calls for one run.
type Agent struct {
	Client  model.Client
	RunDir  *rundir.Run
	Limits  Limits
	Options model.Options
}

// Call is one model call: the step it is about and what the model is told.
type Call struct {
	// Role names the kind of call in events and the record: "triage", "edit_from_words".
	Role string
	// System is the short role prompt.
	System  string
	StepID  string
	Title   string
	Attempt int
	// Task says what the step is and what is asked of the model.
	Task string
	// PreviousResult is the result line of the step before, if there is one.
	PreviousResult string
	// Output is the step's output, already capped (capout.Cap); the call only shortens it
	// further when the whole message would be too long.
	Output string
	// Files are the files the model may read; with AllowEdit also edit. The zero value offers
	// no file tool.
	Files     tools.Files
	AllowEdit bool
	// Tools are further tools the model may call, besides the file tools and finish_step:
	// the step's allowlisted MCP tools.
	Tools []tools.Tool
	// Decisions are the answers the role may give with finish_step; FixIDs are the step's
	// known_fixes, the ids a `fix` decision may name.
	Decisions []string
	FixIDs    []string
	// Timeout replaces Limits.Timeout for this call when it is not zero.
	Timeout time.Duration
}

// Outcome says how a call ended.
type Outcome string

// The outcomes of a call. Anything but OutcomeFinished means the model gave no usable answer.
const (
	OutcomeFinished Outcome = "finished"
	// OutcomeNoFinishStep: the nudges were used up on answers without a tool call.
	OutcomeNoFinishStep Outcome = "no_finish_step"
	// OutcomeInvalidAnswer: the nudges were used up on finish_step calls that were not valid.
	OutcomeInvalidAnswer Outcome = "invalid_answer"
	// OutcomeToolRoundLimit: the model asked for more tool rounds or tool calls than allowed.
	OutcomeToolRoundLimit Outcome = "limit"
	// OutcomeError: the model could not be asked (not reachable, not found, ...).
	OutcomeError Outcome = "error"
)

// Result is what a call came to.
type Result struct {
	Outcome Outcome
	// Finish is the model's valid answer when Outcome is OutcomeFinished.
	Finish tools.Finish
	// Detail says what went wrong when it did.
	Detail     string
	Nudges     int
	ToolRounds int
	// ToolCalls is how many tool calls were run.
	ToolCalls int
	// Edits is how many edit calls changed a file.
	Edits int
	Usage model.Usage
	// ModelTime is the time spent in the model's answers.
	ModelTime time.Duration
	// Record is the path of the conversation file.
	Record string
}

// Run makes the call. The error is for a model that could not be asked, or a run folder that
// could not be written; a model that answered badly is an Outcome.
func (a *Agent) Run(ctx context.Context, call Call) (Result, error) {
	path, err := a.RunDir.NextModelPath(call.StepID)
	if err != nil {
		return Result{}, err
	}
	if err := a.RunDir.CheckIn("model", path); err != nil {
		return Result{}, err
	}
	conversation := newConversation(a, call)

	callCtx, cancel := ctx, context.CancelFunc(func() {})
	timeout := cmp.Or(call.Timeout, a.Limits.Timeout)
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	result, err := conversation.run(callCtx)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		err = fmt.Errorf("the model call took longer than %s: %w", timeout, err)
	}
	result.Record = path
	if err != nil {
		result.Outcome, result.Detail = OutcomeError, err.Error()
	}
	if writeErr := conversation.write(path, result); writeErr != nil {
		return result, errors.Join(err, writeErr)
	}
	if eventErr := conversation.event(rundir.EventModelResult, map[string]any{
		"outcome": result.Outcome, "decision": result.Finish.Decision, "nudges": result.Nudges, "tool_rounds": result.ToolRounds,
		"tokens_in": result.Usage.PromptTokens, "tokens_out": result.Usage.CompletionTokens,
		"model_ms": result.ModelTime.Milliseconds(), "file": path, "detail": result.Detail,
	}); eventErr != nil {
		return result, errors.Join(err, eventErr)
	}
	return result, err
}

// conversation is the state of one call.
type conversation struct {
	agent    *Agent
	call     Call
	messages []model.Message
	defs     []model.ToolDef
	tools    map[string]tools.Tool
	// responses keeps usage and timings of every answer, for the record.
	responses []responseRecord
	info      model.Info
	result    Result
}

func newConversation(agent *Agent, call Call) *conversation {
	c := &conversation{agent: agent, call: call, tools: map[string]tools.Tool{}}
	c.defs = []model.ToolDef{tools.FinishStepDef(call.StepID, call.Decisions, call.FixIDs)}
	if call.Files.Guard != nil {
		c.offer(call.Files.ReadExcerpt())
		if call.AllowEdit {
			c.offer(call.Files.Edit())
		}
	}
	for _, tool := range call.Tools {
		c.offer(tool)
	}
	c.messages = []model.Message{
		{Role: model.RoleSystem, Content: call.System},
		{Role: model.RoleUser, Content: c.firstMessage()},
	}
	return c
}

func (c *conversation) offer(tool tools.Tool) {
	c.defs = append([]model.ToolDef{tool.Def}, c.defs...)
	c.tools[tool.Def.Name] = tool
}

// firstMessage tells the model the step, what to do and what the harness saw. The whole
// message stays within maxPromptBytes: the output gives way first, the task last.
func (c *conversation) firstMessage() string {
	var head strings.Builder
	fmt.Fprintf(&head, "Step %s: %s\n%s\n", c.call.StepID, capout.OneLine(c.call.Title, maxLineRunes), c.call.Task)
	if c.call.PreviousResult != "" {
		fmt.Fprintf(&head, "\nResult line of the step before: %s\n", capout.OneLine(c.call.PreviousResult, maxLineRunes))
	}
	tail := fmt.Sprintf("\nEnd by calling finish_step with step_id %q.", c.call.StepID)

	output := capout.Escape(c.call.Output, "\n\t")
	// The marker capout puts in front of a cut output is not counted against its limit.
	room := maxPromptBytes - head.Len() - len(tail) - len(outputHeading) - capMarkerBytes
	switch {
	case output == "":
	case room < minOutputBytes:
		output = ""
	case len(output) > room:
		output, _ = capout.Cap([]byte(output), 0, room)
	}
	if output != "" {
		head.WriteString(outputHeading + output)
		if !strings.HasSuffix(output, "\n") {
			head.WriteString("\n")
		}
	}
	return capout.TruncateBytes(head.String(), maxPromptBytes-len(tail)) + tail
}

// run is the tool loop.
func (c *conversation) run(ctx context.Context) (Result, error) {
	limits := c.agent.Limits
	var lastProblemWasInvalid bool
	for {
		response, err := c.ask(ctx)
		if err != nil {
			return c.result, err
		}
		c.messages = append(c.messages, response.Message)

		var problem string
		var finished bool
		usesTools := false
		toolCallsInResponse := 0
		for _, toolCall := range response.Message.ToolCalls {
			if toolCall.Name == tools.FinishStepName {
				finish, err := tools.ParseFinish(toolCall.Arguments, c.call.StepID, c.call.Decisions, c.call.FixIDs)
				if err == nil {
					c.result.Outcome, c.result.Finish, finished = OutcomeFinished, finish, true
					break
				}
				problem = err.Error()
				c.answerTool(toolCall, "error: "+problem)
				continue
			}
			if !usesTools {
				usesTools = true
				if c.result.ToolRounds == limits.ToolRounds {
					c.result.Outcome = OutcomeToolRoundLimit
					c.result.Detail = fmt.Sprintf("the model asked for more than %d rounds of tool calls", limits.ToolRounds)
					return c.result, nil
				}
				c.result.ToolRounds++
			}
			if toolCallsInResponse++; toolCallsInResponse > limits.ToolCallsPerResponse {
				c.answerTool(toolCall, fmt.Sprintf("error: at most %d tool calls in one answer; this one was not run", limits.ToolCallsPerResponse))
				continue
			}
			if c.result.ToolCalls == limits.ToolCalls {
				c.result.Outcome = OutcomeToolRoundLimit
				c.result.Detail = fmt.Sprintf("the model asked for more than %d tool calls", limits.ToolCalls)
				return c.result, nil
			}
			if err := ctx.Err(); err != nil {
				return c.result, err
			}
			c.result.ToolCalls++
			answer, err := c.runTool(ctx, toolCall)
			if err != nil {
				return c.result, err
			}
			c.answerTool(toolCall, answer)
		}
		switch {
		case finished:
			return c.result, nil
		case usesTools && problem == "":
			continue
		case problem == "":
			problem = "you answered with text; answer only by calling finish_step"
			lastProblemWasInvalid = false
		default:
			lastProblemWasInvalid = true
		}

		if c.result.Nudges == limits.Nudges {
			c.result.Outcome = OutcomeNoFinishStep
			if lastProblemWasInvalid {
				c.result.Outcome = OutcomeInvalidAnswer
			}
			c.result.Detail = fmt.Sprintf("no valid finish_step after %d nudges: %s", limits.Nudges, problem)
			return c.result, nil
		}
		c.result.Nudges++
		c.messages = append(c.messages, model.Message{
			Role:    model.RoleUser,
			Content: fmt.Sprintf("Call finish_step for step %s now: %s", c.call.StepID, problem),
		})
		if err := c.event(rundir.EventNudge, map[string]any{"nudge": c.result.Nudges, "of": limits.Nudges, "why": problem}); err != nil {
			return c.result, err
		}
	}
}

// ask sends the conversation to the model and records the answer.
func (c *conversation) ask(ctx context.Context) (model.Response, error) {
	response, err := c.agent.Client.Chat(ctx, model.Request{Messages: c.messages, Tools: c.defs, Options: c.agent.Options})
	if err != nil {
		return model.Response{}, err
	}
	if len(c.responses) == 0 {
		c.info = c.agent.Client.Describe(ctx)
	}
	c.responses = append(c.responses, responseRecord{Usage: response.Usage, Timings: response.Timings, DoneReason: response.DoneReason})
	c.result.Usage.PromptTokens += response.Usage.PromptTokens
	c.result.Usage.CompletionTokens += response.Usage.CompletionTokens
	c.result.ModelTime += response.Timings.Total
	err = c.event(rundir.EventModelCall, map[string]any{
		"n": len(c.responses), "tool_calls": len(response.Message.ToolCalls),
		"tokens_in": response.Usage.PromptTokens, "tokens_out": response.Usage.CompletionTokens, "model_ms": response.Timings.Total.Milliseconds(),
	})
	return response, err
}

// runTool runs one tool call and returns what goes back to the model: the result, or the
// error in words, either capped like command output. The error is for the run folder: a tool
// that fails is an answer, not an error. A call to an external tool is an event of its own.
func (c *conversation) runTool(ctx context.Context, call model.ToolCall) (string, error) {
	tool, offered := c.tools[call.Name]
	var text string
	began := time.Now()
	failed := false
	switch {
	case !offered:
		text = fmt.Sprintf("error: there is no tool %q; use one of the offered tools", call.Name)
	default:
		var err error
		if text, err = tool.Run(ctx, call.Arguments); err != nil {
			text, failed = "error: "+err.Error(), true
		} else if call.Name == "edit" {
			c.result.Edits++
		}
	}
	limits := c.agent.Limits
	capped, _ := capout.Cap([]byte(text), limits.OutputLines, limits.OutputBytes)
	if !tool.External {
		return capped, nil
	}
	return capped, c.event(rundir.EventMCPCall, map[string]any{
		"tool": call.Name, "ok": !failed, "ms": time.Since(began).Milliseconds(), "bytes": len(text),
	})
}

func (c *conversation) answerTool(call model.ToolCall, content string) {
	c.messages = append(c.messages, model.Message{Role: model.RoleTool, Content: content, ToolCallID: call.ID, ToolName: call.Name})
}

func (c *conversation) event(eventType string, fields map[string]any) error {
	fields["role"] = c.call.Role
	return c.agent.RunDir.AppendEvent(rundir.Event{Time: time.Now(), Type: eventType, Step: c.call.StepID, Attempt: c.call.Attempt, Fields: fields})
}

// responseRecord is what the record keeps of one answer besides the message, which is in the
// conversation.
type responseRecord struct {
	Usage      model.Usage   `json:"usage"`
	Timings    model.Timings `json:"timings"`
	DoneReason string        `json:"done_reason,omitempty"`
}

// record is model/<step>-<n>.json: everything needed to see, or later train on, the call.
type record struct {
	Step    string     `json:"step"`
	Attempt int        `json:"attempt"`
	Role    string     `json:"role"`
	Model   model.Info `json:"model"`
	// Request is what was offered with every request; the messages are the whole conversation,
	// system prompt first.
	Request struct {
		Tools   []model.ToolDef `json:"tools"`
		Options model.Options   `json:"options"`
	} `json:"request"`
	Messages   []model.Message  `json:"messages"`
	Responses  []responseRecord `json:"responses"`
	Nudges     int              `json:"nudges"`
	ToolRounds int              `json:"tool_rounds"`
	Outcome    Outcome          `json:"outcome"`
	Detail     string           `json:"detail,omitempty"`
	Finish     *tools.Finish    `json:"finish,omitempty"`
	Usage      model.Usage      `json:"usage"`
}

func (c *conversation) write(path string, result Result) error {
	rec := record{
		Step: c.call.StepID, Attempt: c.call.Attempt, Role: c.call.Role, Model: c.info,
		Messages: c.messages, Responses: c.responses, Nudges: result.Nudges, ToolRounds: result.ToolRounds,
		Outcome: result.Outcome, Detail: result.Detail, Usage: result.Usage,
	}
	rec.Request.Tools, rec.Request.Options = c.defs, c.agent.Options
	if result.Outcome == OutcomeFinished {
		rec.Finish = &result.Finish
	}
	content, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return rundir.WriteFileAtomically(path, append(content, '\n'), 0o600)
}
