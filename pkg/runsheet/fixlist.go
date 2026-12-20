package runsheet

import (
	"encoding/json"
	"fmt"
	"strings"
)

// MaxCommitMessageBytes caps the commit message of a fix list: a one-line subject and a short
// reason, not a report.
const MaxCommitMessageBytes = 1000

// fixStepRules are the rules of the steps in a fix list: ids (they name logs and model
// records) and only the two kinds that change files.
var fixStepRules = stepRules{kinds: []Kind{KindEdit, KindEditFromWords}, needID: true}

// FixList is a fixes.json: {"steps": [...], "commit_message": "..."}. The steps are R1 steps
// of kind edit (exact) and edit_from_words. The file comes from outside the harness (a person,
// a model, a tool), so ParseFixList checks everything and ignores fields it does not know.
type FixList struct {
	// Steps are ready to run: defaults filled in, regexes compiled, variables NOT expanded (the
	// list is data, not a sheet: a `${x}` in it is literal text). Their on_fail, retries and
	// timeout are not used; the apply_fixes step's own apply.
	Steps []Step
	// CommitMessage is the list's own message for the commit, if it has one.
	CommitMessage string
}

// ParseFixList reads a fixes.json with 1 to maxSteps steps. Each step is checked like a step of
// a run sheet (unique ids, the fields its kind needs, `verify` for edit_from_words), plus: an
// `edit` needs `new` to be present (it may be empty, which deletes the text) and different from
// `old`, and known_fixes, capture and model_tools are not allowed. Every problem found is
// reported, each naming the step.
func ParseFixList(data []byte, maxSteps int) (*FixList, error) {
	var raw struct {
		Steps         []json.RawMessage `json:"steps"`
		CommitMessage string            `json:"commit_message"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	var problems []string
	switch {
	case len(raw.Steps) == 0:
		problems = append(problems, "steps: at least one step is required")
	case len(raw.Steps) > maxSteps:
		problems = append(problems, fmt.Sprintf("steps: %d steps are more than the limit of %d", len(raw.Steps), maxSteps))
	}
	if len(raw.CommitMessage) > MaxCommitMessageBytes || strings.ContainsRune(raw.CommitMessage, 0) {
		problems = append(problems, fmt.Sprintf("commit_message: at most %d bytes and no NUL byte", MaxCommitMessageBytes))
	}

	list := FixList{CommitMessage: raw.CommitMessage}
	seen := map[string]bool{}
	for i, rawStep := range raw.Steps {
		var step Step
		if err := json.Unmarshal(rawStep, &step); err != nil {
			problems = append(problems, fmt.Sprintf("steps[%d]: %v", i, err))
			continue
		}
		step.applyDefaults()
		where := stepLabel(i, step)
		known := len(problems)
		if seen[step.ID] && step.ID != "" {
			problems = append(problems, where+": id: duplicate")
		}
		seen[step.ID] = true
		problems = append(problems, validateStep(where, step, fixStepRules)...)
		problems = append(problems, validateFixStep(where, rawStep, step)...)
		if len(problems) == known {
			if err := step.compile(); err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", where, err))
			}
			list.Steps = append(list.Steps, step)
		}
	}
	if err := joinProblems(problems); err != nil {
		return nil, err
	}
	return &list, nil
}

// validateFixStep checks what only a fix list's steps must satisfy.
func validateFixStep(where string, rawStep json.RawMessage, step Step) []string {
	var problems []string
	if len(step.KnownFixes) > 0 || len(step.Capture) > 0 || len(step.ModelTools) > 0 {
		problems = append(problems, where+": known_fixes, capture and model_tools are not allowed in a fix list")
	}
	if step.Kind != KindEdit {
		return problems
	}
	// `new` is a plain string in Step, so a missing one cannot be told from an empty one there.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawStep, &fields); err == nil {
		if value, present := fields["new"]; !present || string(value) == "null" {
			problems = append(problems, where+": new: required (an empty string deletes the text)")
		}
	}
	if step.Old != "" && step.Old == step.New {
		problems = append(problems, where+": old and new are the same: nothing would change")
	}
	return problems
}
