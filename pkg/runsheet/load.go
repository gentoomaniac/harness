package runsheet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"gopkg.in/yaml.v3"
)

// placeholder stands in for a captured value while a sheet is checked at load time. It only
// serves to catch unknown variables and bad regexes early; the real value exists at run time.
const placeholder = "x"

// Load reads and validates the run sheet at path. overrides (from --var) set or replace entries
// of the sheet's vars. All problems found are reported together.
func Load(path string, overrides map[string]string) (*Sheet, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sheet, err := Parse(data, overrides)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return sheet, nil
}

// Parse is Load for YAML already in memory. Unknown YAML fields are errors.
func Parse(data []byte, overrides map[string]string) (*Sheet, error) {
	var sheet Sheet
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&sheet); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the run sheet is empty")
		}
		return nil, err
	}

	vars := maps.Clone(sheet.Vars)
	if vars == nil {
		vars = map[string]string{}
	}
	maps.Copy(vars, overrides)
	sheet.Vars = vars
	for i := range sheet.Steps {
		sheet.Steps[i].applyDefaults()
	}

	if err := sheet.validate(); err != nil {
		return nil, err
	}
	return &sheet, nil
}

func (s *Sheet) validate() error {
	var problems []string
	if s.Name == "" {
		problems = append(problems, "name: required")
	}
	if len(s.Steps) == 0 {
		problems = append(problems, "steps: at least one step is required")
	}
	for _, name := range slices.Sorted(maps.Keys(s.Vars)) {
		if !variableName.MatchString(name) {
			problems = append(problems, fmt.Sprintf("vars: invalid variable name %q", name))
		}
	}
	for _, failureType := range slices.Sorted(maps.Keys(s.Report.FailureNames)) {
		if !slices.Contains(FailureTypes, failureType) {
			problems = append(problems, fmt.Sprintf("report.failure_names: unknown failure type %q, known: %v", failureType, FailureTypes))
		}
	}

	captured := map[string]string{}
	seen := map[string]bool{}
	for i, step := range s.Steps {
		where := stepLabel(i, step)
		if seen[step.ID] && step.ID != "" {
			problems = append(problems, fmt.Sprintf("%s: id: duplicate", where))
		}
		seen[step.ID] = true

		problems = append(problems, validateStep(where, step, sheetStepRules)...)
		if _, err := step.Resolve(s.Vars, captured); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", where, err))
		}
		for name := range step.Capture {
			captured[name] = placeholder // available to later steps only
		}
	}
	return joinProblems(problems)
}

// FixList is a fixes.json: the exact edits a judge asks for. The file comes from outside the
// harness (a person, a model, a tool), so ParseFixList checks everything and ignores fields it
// does not know.
type FixList struct {
	Edits []FixEdit
}

// FixEdit replaces the one occurrence of Old in File by New. Reason says why, for the people
// who read the fix list; the harness does not use it.
type FixEdit struct {
	File, Old, New, Reason string
}

// ParseFixList reads a fixes.json: {"edits": [{"file": "", "old": "", "new": "", "reason": ""}]}
// with 1 to maxEdits edits. `file`, `old` and `new` are required (`new` may be empty, which
// deletes the text; `old` may not, nor may it equal `new`); `reason` is optional. Every problem
// found is reported, each naming the edit.
func ParseFixList(data []byte, maxEdits int) (*FixList, error) {
	var raw struct {
		Edits []struct {
			File   *string `json:"file"`
			Old    *string `json:"old"`
			New    *string `json:"new"`
			Reason string  `json:"reason"`
		} `json:"edits"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	var problems []string
	switch {
	case len(raw.Edits) == 0:
		problems = append(problems, "edits: at least one edit is required")
	case len(raw.Edits) > maxEdits:
		problems = append(problems, fmt.Sprintf("edits: %d edits are more than the limit of %d", len(raw.Edits), maxEdits))
	}
	var list FixList
	for i, edit := range raw.Edits {
		where := fmt.Sprintf("edits[%d]", i)
		known := len(problems)
		if edit.File == nil || *edit.File == "" {
			problems = append(problems, where+": file: required")
		}
		if edit.Old == nil || *edit.Old == "" {
			problems = append(problems, where+": old: required, not empty")
		}
		if edit.New == nil {
			problems = append(problems, where+": new: required (an empty string deletes the text)")
		}
		if len(problems) > known {
			continue
		}
		if *edit.Old == *edit.New {
			problems = append(problems, where+": old and new are the same: nothing would change")
		}
		list.Edits = append(list.Edits, FixEdit{File: *edit.File, Old: *edit.Old, New: *edit.New, Reason: edit.Reason})
	}
	if err := joinProblems(problems); err != nil {
		return nil, err
	}
	return &list, nil
}
