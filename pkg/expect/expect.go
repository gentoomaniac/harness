// Package expect checks the result of a command against what a run sheet expects.
//
// The harness never takes a model's word that a step worked; it applies an Expect to the real
// exit code, output and files. Patterns are compiled once (Compile, at load time), not on every
// check.
package expect

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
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
	// Output is stdout and stderr together, in the order they were written. `last_line` reads
	// it only when OutputFile is empty.
	Output string
	// OutputFile, if set, holds the whole output; `last_line`, `output_empty`, `contains` and
	// `not_contains` then read it instead of Output, so they see all of it.
	OutputFile string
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

// MaxLine is the longest output line the checks (and the engine) read. A longer one cannot be matched
// reliably, so it fails the check instead of being cut (a cut could hide a forbidden match).
const MaxLine = 16 << 20

// PathResolver turns the path of a `files` check into the file to read, or says why the path is
// refused.
type PathResolver func(path string) (string, error)

// Check applies e to r. File paths are resolved against baseDir and must stay inside it.
// An Expect that was not compiled fails every check, as a programming error made visible.
func Check(e Expect, r Result, baseDir string) Outcome {
	return CheckResolving(e, r, func(path string) (string, error) {
		if !filepath.IsLocal(path) {
			return "", errors.New("path must be relative and stay inside the base directory")
		}
		return filepath.Join(baseDir, path), nil
	})
}

// CheckResolving is Check with the caller deciding where `files` paths point (the engine
// resolves them through pathguard).
func CheckResolving(e Expect, r Result, resolve PathResolver) Outcome {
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
		last, err := lastLine(r)
		switch {
		case err != nil:
			failures = append(failures, "last_line cannot be checked: "+err.Error())
		case !e.compiled.lastLine.re.MatchString(last):
			failures = append(failures, fmt.Sprintf("last line %s does not match %s", quote(last), quote(e.compiled.lastLine.source)))
		}
	}
	failures = append(failures, checkOutput(e, r)...)

	for i, f := range e.Files {
		failures = append(failures, checkFile(f, e.compiled.files[i], resolve)...)
	}
	return Outcome{Failures: failures}
}

// lastLine is the last non-blank line of the whole output: read from the end of r.OutputFile
// when there is one, so a long output is not judged by its in-memory tail.
func lastLine(r Result) (string, error) {
	if r.OutputFile == "" {
		return capout.LastLine([]byte(r.Output)), nil
	}
	return capout.LastLineOfFile(r.OutputFile, MaxLine)
}

// checkOutput applies output_empty, contains and not_contains to the whole output: the file
// r.OutputFile if set, else r.Output. A file that cannot be read fails the check.
func checkOutput(e Expect, r Result) []string {
	if !e.OutputEmpty && len(e.compiled.contains) == 0 && len(e.compiled.notContains) == 0 {
		return nil
	}
	var source io.Reader = strings.NewReader(r.Output)
	if r.OutputFile != "" {
		file, err := os.Open(r.OutputFile)
		if err != nil {
			return []string{"output cannot be read: " + err.Error()}
		}
		defer file.Close()
		source = file
	}
	text, err := scanText(source, e.compiled.contains, e.compiled.notContains)
	if err != nil {
		return []string{"output cannot be read: " + err.Error()}
	}
	var failures []string
	if e.OutputEmpty && text.hasContent {
		failures = append(failures, "output is not empty")
	}
	return append(failures, text.failures("output", e.compiled.contains, e.compiled.notContains)...)
}

func checkFile(f FileCheck, c compiledFile, resolve PathResolver) []string {
	name := "file " + f.Path
	path, err := resolve(f.Path)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", name, err)}
	}
	file, err := os.Open(path)
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot read: %v", name, err)}
	}
	defer file.Close()
	text, err := scanText(file, c.contains, c.notContains)
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot read: %v", name, err)}
	}
	return text.failures(name, c.contains, c.notContains)
}

// textScan is what scanText found in a text.
type textScan struct {
	hasContent bool
	found      []bool // per contains pattern
	forbidden  []bool // per not_contains pattern
}

// scanText reads r line by line (a line is at most MaxLine bytes) and matches every pattern
// against every line, so a log of any size is checked without being held in memory.
func scanText(r io.Reader, contains, notContains []pattern) (textScan, error) {
	scan := textScan{found: make([]bool, len(contains)), forbidden: make([]bool, len(notContains))}
	reader := bufio.NewReader(r)
	var line []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > MaxLine {
			return scan, fmt.Errorf("a line is longer than %d bytes", MaxLine)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return scan, err
		}
		text := bytes.TrimSuffix(line, []byte("\n"))
		scan.hasContent = scan.hasContent || len(bytes.TrimSpace(text)) > 0
		for i, p := range contains {
			scan.found[i] = scan.found[i] || p.re.Match(text)
		}
		for i, p := range notContains {
			scan.forbidden[i] = scan.forbidden[i] || p.re.Match(text)
		}
		line = line[:0]
		if err != nil {
			return scan, nil
		}
	}
}

// failures reports each required pattern that is missing and each forbidden one that is found.
func (s textScan) failures(subject string, contains, notContains []pattern) []string {
	var failures []string
	for i, p := range contains {
		if !s.found[i] {
			failures = append(failures, fmt.Sprintf("%s does not contain %s", subject, quote(p.source)))
		}
	}
	for i, p := range notContains {
		if s.forbidden[i] {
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
