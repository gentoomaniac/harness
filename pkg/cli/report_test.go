package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

// reportEnv makes a workspace with one run whose journal holds the given reason and returns the
// environment, the run and the buffers the command prints to.
func reportEnv(t *testing.T, reason string) (Env, *rundir.Run, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	run, err := rundir.Create(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.SaveState(&rundir.State{RunID: run.ID, Status: rundir.StatusRunning, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	err = run.AppendEvent(rundir.Event{Time: time.Now(), Type: rundir.EventStepEnd, Step: "a", Fields: map[string]any{"ok": false, "reason": reason}})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	return Env{Workspace: root, Stdout: &stdout, Stderr: &stderr}, run, &stdout, &stderr
}

func TestReportJSONEscapesBidiAndNonPrintableCharacters(t *testing.T) {
	// U+202E reverses what follows, U+200B is invisible, U+E0041 is a tag character outside the
	// basic plane.
	env, _, stdout, _ := reportEnv(t, "x\u202ey\u200bz\U000E0041")
	if err := env.Report("", true); err != nil {
		t.Fatal(err)
	}
	out := stdout.String()
	for _, r := range out {
		if r >= 0x80 {
			t.Errorf("raw character %U in the JSON output", r)
		}
	}
	for _, want := range []string{`x\u202ey\u200bz\udb40\udc41`} {
		if !strings.Contains(out, want) {
			t.Errorf("JSON lacks %q:\n%s", want, out)
		}
	}
}

func TestReportReleasesTheLockItTookToSave(t *testing.T) {
	env, run, _, _ := reportEnv(t, "expect_failed")
	if err := env.Report("", false); err != nil {
		t.Fatal(err)
	}
	if run.Locked() {
		t.Error("the run is still locked after harness report")
	}
}

func TestReportDoesNotWriteOverARunThatIsLive(t *testing.T) {
	env, run, stdout, stderr := reportEnv(t, "expect_failed")
	if err := run.Lock(); err != nil {
		t.Fatal(err)
	}
	if err := env.Report("", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(run.Path("report.md")); err == nil {
		t.Error("report.md was written while a harness held the run's lock")
	}
	if !strings.Contains(stdout.String(), "Live, not saved") || !strings.Contains(stderr.String(), "not saved") {
		t.Errorf("the live report is not marked:\n%s\n%s", stdout, stderr)
	}

	run.Unlock()
	stdout.Reset()
	if err := env.Report("", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(run.Path("report.md")); err != nil || strings.Contains(stdout.String(), "Live, not saved") {
		t.Errorf("report.md not written once the lock is free (%v):\n%s", err, stdout)
	}
}
