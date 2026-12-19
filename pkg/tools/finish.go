package tools

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/model"
)

// FinishStepName is the tool that ends a model call.
const FinishStepName = "finish_step"

// The longest `result_line` and `notes` of a finish_step, in characters (R7).
const (
	MaxResultLineRunes = 200
	MaxNotesRunes      = 300
)

// The decisions of a finish_step.
const (
	DecisionDone     = "done"
	DecisionRetry    = "retry"
	DecisionFix      = "fix"
	DecisionEscalate = "escalate"
)

// decisionMeanings say in a few words what each decision does; a call offers only the
// decisions its role may take.
var decisionMeanings = map[string]string{
	DecisionDone:     "done: the step's work is finished",
	DecisionRetry:    "retry: run the step again",
	DecisionFix:      "fix: apply a known fix",
	DecisionEscalate: "escalate: hand over to a person",
}

// Finish is a valid finish_step answer.
type Finish struct {
	StepID     string `json:"step_id"`
	Decision   string `json:"decision"`
	ResultLine string `json:"result_line"`
	Notes      string `json:"notes,omitempty"`
	// FixID is set when Decision is fix: one of the step's known_fixes.
	FixID string `json:"fix_id,omitempty"`
}

// FinishStepDef is the finish_step tool for one step. decisions are the answers the role may
// give; fixIDs are the step's known_fixes, which a `fix` decision names.
func FinishStepDef(stepID string, decisions, fixIDs []string) model.ToolDef {
	fixID := map[string]any{"type": "string", "description": "for decision fix: which known fix to apply"}
	description := "Ends the call. Answer only by calling this."
	var meanings []string
	for _, decision := range decisions {
		meanings = append(meanings, decisionMeanings[decision])
	}
	if slices.Contains(decisions, DecisionFix) {
		fixID["enum"] = fixIDs
		description += " Decision fix needs fix_id, one of " + strings.Join(fixIDs, ", ") + "."
	}
	return model.ToolDef{
		Name:        FinishStepName,
		Description: description,
		Parameters: schema(map[string]any{
			"step_id":     map[string]any{"type": "string", "enum": []string{stepID}},
			"decision":    map[string]any{"type": "string", "enum": decisions, "description": strings.Join(meanings, "; ")},
			"result_line": map[string]any{"type": "string", "description": fmt.Sprintf("one line of at most %d characters saying what you did or found", MaxResultLineRunes)},
			"notes":       map[string]any{"type": "string", "description": fmt.Sprintf("at most %d characters", MaxNotesRunes)},
			"fix_id":      fixID,
		}, "step_id", "decision", "result_line"),
	}
}

// ParseFinish checks the arguments of a finish_step call against its schema: the step, one of
// decisions, fixIDs for a fix. The error says what is wrong, in words for the model. Fields the
// schema does not have are ignored: small models add some, and none of them matters.
func ParseFinish(arguments json.RawMessage, stepID string, decisions, fixIDs []string) (Finish, error) {
	var finish Finish
	if err := json.Unmarshal(arguments, &finish); err != nil {
		return Finish{}, fmt.Errorf("the arguments are not valid: %w", err)
	}
	switch {
	case finish.StepID != stepID:
		return Finish{}, fmt.Errorf("step_id must be %q, not %q", stepID, finish.StepID)
	case !slices.Contains(decisions, finish.Decision):
		return Finish{}, fmt.Errorf("decision must be one of %s, not %q", strings.Join(decisions, ", "), finish.Decision)
	case strings.TrimSpace(finish.ResultLine) == "":
		return Finish{}, fmt.Errorf("result_line is required: one line saying what you did or found")
	case utf8.RuneCountInString(finish.ResultLine) > MaxResultLineRunes || strings.IndexFunc(finish.ResultLine, capout.IsUnsafe) >= 0:
		return Finish{}, fmt.Errorf("result_line must be one line of at most %d characters, without line breaks or other control characters", MaxResultLineRunes)
	case utf8.RuneCountInString(finish.Notes) > MaxNotesRunes:
		return Finish{}, fmt.Errorf("notes has %d characters, at most %d are allowed", utf8.RuneCountInString(finish.Notes), MaxNotesRunes)
	case strings.IndexFunc(finish.Notes, func(r rune) bool { return r != '\n' && capout.IsUnsafe(r) }) >= 0:
		return Finish{}, fmt.Errorf("notes must not hold control characters other than line breaks")
	case finish.Decision == DecisionFix && !slices.Contains(fixIDs, finish.FixID):
		if len(fixIDs) == 0 {
			return Finish{}, fmt.Errorf("this step has no known fixes, so decision fix is not possible")
		}
		return Finish{}, fmt.Errorf("fix_id must be one of %s, not %q", strings.Join(fixIDs, ", "), finish.FixID)
	}
	if finish.Decision != DecisionFix {
		finish.FixID = ""
	}
	return finish, nil
}
