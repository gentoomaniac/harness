// Package expect checks the result of a command against what a run sheet expects.
//
// The harness never takes a model's word that a step worked; it applies an Expect to the real
// exit code, output and files. Patterns are compiled once (Compile, at load time), not on every
// check.
package expect

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gentoomaniac/local-harness/pkg/capout"
)

// The `regex:"true"` tags mark the fields that hold regexes; pkg/runsheet reads them to quote
// captured values inserted into a pattern.

// Expect lists the checks a result must pass; all given checks must pass.
// Call Compile before Check.
type Expect struct {
	// ExitCode is the expected exit code; nil means 0.
	ExitCode *int `yaml:"exit_code,omitempty" json:"exit_code,omitempty"`
	// LastLine is a regex the last non-blank output line must match.
	LastLine string `yaml:"last_line,omitempty" json:"last_line,omitempty" regex:"true"`
	// OutputEmpty requires the output to hold only whitespace.
	OutputEmpty bool `yaml:"output_empty,omitempty" json:"output_empty,omitempty"`
	// Contains are regexes that must each match somewhere in the output.
	Contains Patterns `yaml:"contains,omitempty" json:"contains,omitempty" regex:"true"`
	// NotContains are regexes that must not match anywhere in the output.
	NotContains Patterns `yaml:"not_contains,omitempty" json:"not_contains,omitempty" regex:"true"`
	// Files are checks on files, with paths relative to the base directory given to Check.
	Files []FileCheck `yaml:"files,omitempty" json:"files,omitempty"`

	compiled compiled
}

// FileCheck checks the content of one file.
type FileCheck struct {
	Path        string   `yaml:"path" json:"path"`
	Contains    Patterns `yaml:"contains,omitempty" json:"contains,omitempty" regex:"true"`
	NotContains Patterns `yaml:"not_contains,omitempty" json:"not_contains,omitempty" regex:"true"`
}

// Result is what a command left behind.
type Result struct {
	ExitCode int
	// Output is stdout and stderr together, in the order they were written.
	Output string
}

// Outcome is the verdict of Check.
type Outcome struct {
	// Failures has one short human reason per failed check, in a fixed order.
	Failures []string
}

// OK reports whether every check passed.
func (o Outcome) OK() bool { return len(o.Failures) == 0 }

// String joins the failures for an incident file or a log line.
func (o Outcome) String() string {
	if o.OK() {
		return "all checks passed"
	}
	return strings.Join(o.Failures, "; ")
}

// pattern keeps the source next to the compiled regex for failure messages.
type pattern struct {
	source string
	re     *regexp.Regexp
}

type compiled struct {
	lastLine     *pattern
	contains     []pattern
	notContains  []pattern
	files        []compiledFile
	hasBeenBuilt bool
}

type compiledFile struct {
	contains    []pattern
	notContains []pattern
}

// Compile validates and compiles every pattern, reporting all bad ones at once. `contains` and
// `not_contains` patterns match per line, so `^` and `$` anchor lines, not the whole output.
func (e *Expect) Compile() error {
	var errs []error
	var c compiled
	var err error

	if e.LastLine != "" {
		p, err := compilePattern(e.LastLine, "")
		if err != nil {
			errs = append(errs, fmt.Errorf("last_line: %w", err))
		} else {
			c.lastLine = &p
		}
	}
	c.contains, err = compilePatterns("contains", e.Contains)
	errs = append(errs, err)
	c.notContains, err = compilePatterns("not_contains", e.NotContains)
	errs = append(errs, err)

	for i, f := range e.Files {
		var cf compiledFile
		if f.Path == "" {
			errs = append(errs, fmt.Errorf("files[%d]: path is required", i))
		}
		cf.contains, err = compilePatterns(fmt.Sprintf("files[%d].contains", i), f.Contains)
		errs = append(errs, err)
		cf.notContains, err = compilePatterns(fmt.Sprintf("files[%d].not_contains", i), f.NotContains)
		errs = append(errs, err)
		c.files = append(c.files, cf)
	}

	if err := errors.Join(errs...); err != nil {
		return err
	}
	c.hasBeenBuilt = true
	e.compiled = c
	return nil
}

func compilePatterns(field string, patterns Patterns) ([]pattern, error) {
	var errs []error
	res := make([]pattern, 0, len(patterns))
	for i, p := range patterns {
		re, err := compilePattern(p, "(?m)")
		if err != nil {
			errs = append(errs, fmt.Errorf("%s[%d]: %w", field, i, err))
			continue
		}
		res = append(res, re)
	}
	return res, errors.Join(errs...)
}

func compilePattern(source, flags string) (pattern, error) {
	if source == "" {
		return pattern{}, errors.New("empty pattern would match everything")
	}
	re, err := regexp.Compile(flags + source)
	if err != nil {
		return pattern{}, fmt.Errorf("invalid regex %q: %w", source, err)
	}
	return pattern{source: source, re: re}, nil
}

// Check applies e to r. File paths are resolved against baseDir and must stay inside it.
// An Expect that was not compiled fails every check, as a programming error made visible.
func Check(e Expect, r Result, baseDir string) Outcome {
	if !e.compiled.hasBeenBuilt {
		return Outcome{Failures: []string{"expect was not compiled (call Compile at load time)"}}
	}

	var failures []string
	wantExit := 0
	if e.ExitCode != nil {
		wantExit = *e.ExitCode
	}
	if r.ExitCode != wantExit {
		failures = append(failures, fmt.Sprintf("exit code %d, expected %d", r.ExitCode, wantExit))
	}

	if e.compiled.lastLine != nil {
		last := capout.LastLine([]byte(r.Output))
		if !e.compiled.lastLine.re.MatchString(last) {
			failures = append(failures, fmt.Sprintf("last line %s does not match %s", quote(last), quote(e.compiled.lastLine.source)))
		}
	}
	if e.OutputEmpty && strings.TrimSpace(r.Output) != "" {
		failures = append(failures, "output is not empty")
	}
	failures = append(failures, checkText("output", r.Output, e.compiled.contains, e.compiled.notContains)...)

	for i, f := range e.Files {
		failures = append(failures, checkFile(f, e.compiled.files[i], baseDir)...)
	}
	return Outcome{Failures: failures}
}

func checkFile(f FileCheck, c compiledFile, baseDir string) []string {
	name := "file " + f.Path
	if !filepath.IsLocal(f.Path) {
		return []string{name + ": path must be relative and stay inside the base directory"}
	}
	content, err := os.ReadFile(filepath.Join(baseDir, f.Path))
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot read: %v", name, err)}
	}
	return checkText(name, string(content), c.contains, c.notContains)
}

// checkText reports each required pattern that is missing and each forbidden one that is found.
func checkText(subject, text string, contains, notContains []pattern) []string {
	var failures []string
	for _, p := range contains {
		if !p.re.MatchString(text) {
			failures = append(failures, fmt.Sprintf("%s does not contain %s", subject, quote(p.source)))
		}
	}
	for _, p := range notContains {
		if p.re.MatchString(text) {
			failures = append(failures, fmt.Sprintf("%s contains forbidden %s", subject, quote(p.source)))
		}
	}
	return failures
}

// maxQuoted keeps incident lines short when a whole log line is quoted.
const maxQuoted = 80

func quote(s string) string {
	if runes := []rune(s); len(runes) > maxQuoted {
		s = string(runes[:maxQuoted]) + "..."
	}
	return fmt.Sprintf("%q", s)
}
