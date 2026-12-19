package expect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func intPtr(n int) *int { return &n }

func TestCheck(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "SUMMARY.md"), []byte("make check: PASS\nvalidate: PASS\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		expect   Expect
		result   Result
		failures []string // substrings, one per expected failure, in order
	}{
		{name: "zero expect passes on exit 0", result: Result{Output: "anything"}},
		{
			name: "default exit code is 0", result: Result{ExitCode: 2},
			failures: []string{"exit code 2, expected 0"},
		},
		{name: "explicit exit code", expect: Expect{ExitCode: intPtr(3)}, result: Result{ExitCode: 3}},
		{
			name: "explicit exit code differs", expect: Expect{ExitCode: intPtr(3)}, result: Result{ExitCode: 0},
			failures: []string{"exit code 0, expected 3"},
		},
		{name: "last line matches", expect: Expect{LastLine: `^OK$`}, result: Result{Output: "a\nOK\n\n"}},
		{
			name: "last line differs", expect: Expect{LastLine: `^OK$`}, result: Result{Output: "OK\nFAIL x\n"},
			failures: []string{`last line "FAIL x" does not match "^OK$"`},
		},
		{
			name: "last line of empty output", expect: Expect{LastLine: `^OK$`},
			failures: []string{`last line "" does not match`},
		},
		{name: "output empty ok", expect: Expect{OutputEmpty: true}, result: Result{Output: " \n\t"}},
		{name: "output empty with crlf and no-break space", expect: Expect{OutputEmpty: true}, result: Result{Output: "\r\n \u00a0\n\t\r\n"}},
		{
			name: "output not empty", expect: Expect{OutputEmpty: true}, result: Result{Output: " M file.go\n"},
			failures: []string{"output is not empty"},
		},
		{
			name: "contains and not_contains per line", result: Result{Output: "run=1 ok\nstage FAIL\n"},
			expect:   Expect{Contains: Patterns{`^run=\d+ ok$`}, NotContains: Patterns{`^\S+ +FAIL`}},
			failures: []string{`output contains forbidden "^\\S+ +FAIL"`},
		},
		{
			name: "contains missing", result: Result{Output: "hello"},
			expect:   Expect{Contains: Patterns{"hello", "world"}},
			failures: []string{`output does not contain "world"`},
		},
		{
			name: "every failure is listed", result: Result{ExitCode: 1, Output: "x"},
			expect:   Expect{LastLine: "^y$", Contains: Patterns{"z"}},
			failures: []string{"exit code 1", "last line", `does not contain "z"`},
		},
		{
			name: "file checks pass", result: Result{},
			expect: Expect{Files: []FileCheck{{
				Path: "SUMMARY.md", Contains: Patterns{"make check: PASS", "validate: PASS"}, NotContains: Patterns{"FAIL"},
			}}},
		},
		{
			name:   "file checks fail",
			expect: Expect{Files: []FileCheck{{Path: "SUMMARY.md", Contains: Patterns{"stretch gate: PASS"}, NotContains: Patterns{"validate"}}}},
			failures: []string{
				`file SUMMARY.md does not contain "stretch gate: PASS"`,
				`file SUMMARY.md contains forbidden "validate"`,
			},
		},
		{
			name: "missing file", expect: Expect{Files: []FileCheck{{Path: "nope.md", Contains: Patterns{"x"}}}},
			failures: []string{"file nope.md: cannot read"},
		},
		{
			name: "file outside the base dir", expect: Expect{Files: []FileCheck{{Path: "../SUMMARY.md"}}},
			failures: []string{"must be relative and stay inside"},
		},
		{
			name: "long quoted line is shortened", expect: Expect{LastLine: "^OK$"},
			result:   Result{Output: strings.Repeat("x", 200)},
			failures: []string{strings.Repeat("x", 80) + `..."`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.expect.Compile(); err != nil {
				t.Fatalf("Compile() = %v", err)
			}
			got := Check(tt.expect, tt.result, base)
			if len(got.Failures) != len(tt.failures) {
				t.Fatalf("failures = %q, want %d matching %q", got.Failures, len(tt.failures), tt.failures)
			}
			for i, want := range tt.failures {
				if !strings.Contains(got.Failures[i], want) {
					t.Errorf("failure %d = %q, want it to contain %q", i, got.Failures[i], want)
				}
			}
			if got.OK() != (len(tt.failures) == 0) {
				t.Errorf("OK() = %v with failures %q", got.OK(), got.Failures)
			}
		})
	}
}

func TestCheckRequiresCompile(t *testing.T) {
	got := Check(Expect{}, Result{}, t.TempDir())
	if got.OK() || !strings.Contains(got.String(), "not compiled") {
		t.Errorf("Check() on an uncompiled Expect = %v", got)
	}
}

func TestOutcomeString(t *testing.T) {
	if got := (Outcome{}).String(); got != "all checks passed" {
		t.Errorf("got %q", got)
	}
	if got := (Outcome{Failures: []string{"a", "b"}}).String(); got != "a; b" {
		t.Errorf("got %q", got)
	}
}

func TestCompileErrors(t *testing.T) {
	tests := []struct {
		name   string
		expect Expect
		want   []string
	}{
		{name: "bad last_line", expect: Expect{LastLine: "("}, want: []string{"last_line: invalid regex"}},
		{name: "bad contains", expect: Expect{Contains: Patterns{"ok", "[a"}}, want: []string{"contains[1]: invalid regex"}},
		{name: "empty not_contains", expect: Expect{NotContains: Patterns{""}}, want: []string{"not_contains[0]: empty pattern"}},
		{
			name:   "file without path and bad pattern",
			expect: Expect{Files: []FileCheck{{Contains: Patterns{"("}}}},
			want:   []string{"files[0]: path is required", "files[0].contains[0]: invalid regex"},
		},
		{
			name:   "all problems at once",
			expect: Expect{LastLine: "(", Contains: Patterns{"("}},
			want:   []string{"last_line", "contains[0]"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.expect.Compile()
			if err == nil {
				t.Fatal("Compile() = nil, want an error")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestPatternsDecoding(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		json    string
		want    Patterns
		wantErr bool
	}{
		{name: "string", yaml: "contains: ok", json: `{"contains": "ok"}`, want: Patterns{"ok"}},
		{name: "list", yaml: "contains: [ok, done]", json: `{"contains": ["ok", "done"]}`, want: Patterns{"ok", "done"}},
		{name: "map is an error", yaml: "contains: {a: b}", json: `{"contains": {"a": "b"}}`, wantErr: true},
		{name: "list of numbers is an error", yaml: "contains: [[1]]", json: `{"contains": [1]}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var fromYAML, fromJSON Expect
			errYAML := yaml.Unmarshal([]byte(tt.yaml), &fromYAML)
			errJSON := json.Unmarshal([]byte(tt.json), &fromJSON)
			if (errYAML != nil) != tt.wantErr || (errJSON != nil) != tt.wantErr {
				t.Fatalf("errors = %v (yaml), %v (json), wantErr %v", errYAML, errJSON, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if strings.Join(fromYAML.Contains, ",") != strings.Join(tt.want, ",") ||
				strings.Join(fromJSON.Contains, ",") != strings.Join(tt.want, ",") {
				t.Errorf("yaml %q, json %q, want %q", fromYAML.Contains, fromJSON.Contains, tt.want)
			}
		})
	}
}
