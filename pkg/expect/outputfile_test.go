package expect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustCompile(t *testing.T, e Expect) Expect {
	t.Helper()
	if err := e.Compile(); err != nil {
		t.Fatal(err)
	}
	return e
}

// The in-memory output is only the end of a long output; the checks must see the whole file.
func TestOutputFileIsCheckedInFull(t *testing.T) {
	log := filepath.Join(t.TempDir(), "out.log")
	content := "FAIL early line\n" + strings.Repeat("filler line\n", 10000) + "OK last line\n"
	if err := os.WriteFile(log, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tail := Result{Output: "OK last line\n", OutputFile: log}

	forbidden := mustCompile(t, Expect{NotContains: Patterns{"^FAIL "}})
	if got := Check(forbidden, tail, t.TempDir()); got.OK() {
		t.Error("a forbidden line outside the tail was not found")
	}
	required := mustCompile(t, Expect{Contains: Patterns{"^FAIL early"}, LastLine: "^OK"})
	if got := Check(required, tail, t.TempDir()); !got.OK() {
		t.Errorf("a required line outside the tail was not found: %v", got)
	}
	empty := mustCompile(t, Expect{OutputEmpty: true})
	if got := Check(empty, tail, t.TempDir()); got.OK() {
		t.Error("output_empty ignored the file")
	}
}

func TestUnreadableOutputFileFailsClosed(t *testing.T) {
	e := mustCompile(t, Expect{NotContains: Patterns{"FAIL"}})
	got := Check(e, Result{OutputFile: filepath.Join(t.TempDir(), "missing.log")}, t.TempDir())
	if got.OK() || !strings.Contains(got.String(), "output cannot be read") {
		t.Errorf("Check() = %v", got)
	}
}

func TestOverlongLineFailsClosed(t *testing.T) {
	log := filepath.Join(t.TempDir(), "out.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("x", MaxLine+1)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := mustCompile(t, Expect{NotContains: Patterns{"FAIL"}})
	if got := Check(e, Result{OutputFile: log}, t.TempDir()); got.OK() {
		t.Error("a line too long to match passed not_contains")
	}
}

func TestCheckResolvingRefusal(t *testing.T) {
	e := mustCompile(t, Expect{Files: []FileCheck{{Path: "secret.txt", Contains: Patterns{"x"}}}})
	got := CheckResolving(e, Result{}, func(string) (string, error) { return "", errors.New("denied path") })
	if got.OK() || !strings.Contains(got.String(), "file secret.txt: denied path") {
		t.Errorf("CheckResolving() = %v", got)
	}
}
