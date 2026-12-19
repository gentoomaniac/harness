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

// Fixes is a fix list: the steps a judge asks for and an optional commit message. The
// apply_fixes step's own commit_message wins over this one.
type Fixes struct {
	Steps         []Step `json:"steps"`
	CommitMessage string `json:"commit_message,omitempty"`
}

// LoadFixes reads and validates a fixes.json file.
func LoadFixes(path string) (*Fixes, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fixes, err := ParseFixes(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return fixes, nil
}

// ParseFixes is LoadFixes for JSON already in memory. It checks the structure; patterns and
// variables are checked by Resolve, which the engine calls for all steps before it applies the
// first one.
func ParseFixes(data []byte) (*Fixes, error) {
	var fixes Fixes
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixes); err != nil {
		return nil, err
	}

	var problems []string
	if len(fixes.Steps) == 0 {
		problems = append(problems, "steps: at least one step is required")
	}
	for i := range fixes.Steps {
		fixes.Steps[i].applyDefaults()
		where := fmt.Sprintf("steps[%d]", i)
		problems = append(problems, validateStep(where, fixes.Steps[i], fixListStepRules)...)
	}
	if err := joinProblems(problems); err != nil {
		return nil, err
	}
	return &fixes, nil
}

// Resolve resolves every step of the list (see Step.Resolve), so a bad variable or pattern is
// found before the first edit is applied.
func (f *Fixes) Resolve(vars, captured map[string]string) ([]Step, error) {
	var errs []error
	resolved := make([]Step, 0, len(f.Steps))
	for i, step := range f.Steps {
		r, err := step.Resolve(vars, captured)
		if err != nil {
			errs = append(errs, fmt.Errorf("steps[%d]: %w", i, err))
		}
		resolved = append(resolved, r)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return resolved, nil
}
