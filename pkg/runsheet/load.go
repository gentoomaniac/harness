package runsheet

import (
	"bytes"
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

		if step.Kind == KindApplyFixes && step.Then != "" && i != len(s.Steps)-1 {
			problems = append(problems, fmt.Sprintf("%s: then: the run ends with the follow-up, so the step must be the last one", where))
		}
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
