package expect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// last_line must be the complete last line of the file, however long, and never a cut of it.
func TestLastLineIsReadFromTheFileEnd(t *testing.T) {
	long := strings.Repeat("x", 300<<10) + " DONE"
	log := filepath.Join(t.TempDir(), "out.log")
	if err := os.WriteFile(log, []byte("early\n"+long+"\n\n  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The in-memory output holds only the end of the long line, which would match too.
	got := Result{Output: " DONE\n", OutputFile: log}

	whole := mustCompile(t, Expect{LastLine: "^x+ DONE$"})
	if outcome := Check(whole, got, t.TempDir()); !outcome.OK() {
		t.Errorf("complete last line not seen: %v", outcome.Failures)
	}
	cutOnly := mustCompile(t, Expect{LastLine: "^ DONE$"})
	if outcome := Check(cutOnly, got, t.TempDir()); outcome.OK() {
		t.Error("last_line matched the in-memory tail instead of the file")
	}
}

func TestLastLineOverTheCapFailsWithAReason(t *testing.T) {
	log := filepath.Join(t.TempDir(), "out.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("x", MaxLine+1)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := mustCompile(t, Expect{LastLine: "x"})
	outcome := Check(e, Result{OutputFile: log}, t.TempDir())
	if outcome.OK() || !strings.Contains(strings.Join(outcome.Failures, "\n"), "too long") {
		t.Errorf("failures = %v", outcome.Failures)
	}
}
