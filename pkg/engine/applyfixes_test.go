package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// applyFixesSheet is a sheet with one apply_fixes step; extra is more fields of the step.
func applyFixesSheet(extra string) string {
	return "name: fixes\nsteps:\n  - id: apply\n    kind: apply_fixes\n    fixes: fixes.json\n" + extra
}

// fourFilesRepo is a git workspace with four tracked files that each say "broken".
func fourFilesRepo(t *testing.T) *workspace {
	t.Helper()
	ws := newWorkspace(t)
	ws.gitInit()
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		ws.write(name, "state: broken\n")
		ws.git("add", name)
	}
	ws.git("commit", "-q", "-m", "four files")
	return ws
}

const fourEdits = `{"edits": [
	{"file": "a.txt", "old": "broken", "new": "fixed", "reason": "a"},
	{"file": "b.txt", "old": "broken", "new": "fixed"},
	{"file": "c.txt", "old": "state: broken", "new": "state: fixed"},
	{"file": "d.txt", "old": "broken", "new": "fixed", "confidence": "high"}
], "judge": "ignored"}`

// AT 7: four exact edits from fixes.json are applied by the harness, the verify command passes
// and one commit holds the four files.
func TestAT7FourEditsAreAppliedVerifiedAndCommittedOnce(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", fourEdits)
	before := ws.head()
	engine, run := ws.engine(applyFixesSheet(`    verify: {command: cat a.txt b.txt c.txt d.txt, expect: {not_contains: broken}}
    commit_message: Apply the judge's fixes
`))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		if got := ws.read(name); got != "state: fixed\n" {
			t.Errorf("%s = %q", name, got)
		}
	}
	if count := ws.git("rev-list", "--count", before+"..HEAD"); count != "1" {
		t.Errorf("%s commits were made, want 1", count)
	}
	if files := ws.git("show", "--name-only", "--format=%s", "HEAD"); files != "Apply the judge's fixes\n\na.txt\nb.txt\nc.txt\nd.txt" {
		t.Errorf("the commit = %q", files)
	}
	if types := eventTypes(t, run); countType(types, "fixes_applied") != 1 {
		t.Errorf("events = %v", types)
	}
}

func TestApplyFixesWithoutACommitMessageLeavesTheFilesUncommitted(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", fourEdits)
	before := ws.head()
	engine, _ := ws.engine(applyFixesSheet(""))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if ws.head() != before || ws.read("a.txt") != "state: fixed\n" {
		t.Error("the edits must be applied and not committed")
	}
}

func TestApplyFixesChangesNothingWhenOneEditDoesNotApply(t *testing.T) {
	tests := []struct {
		name, last, want string
	}{
		{"old text missing", `{"file": "d.txt", "old": "absent", "new": "x"}`, "occurs 0 times"},
		{"old text twice", `{"file": "d.txt", "old": "t", "new": "x"}`, "occurs 2 times"},
		{"file missing", `{"file": "nope.txt", "old": "a", "new": "x"}`, "no such file"},
		{"outside the workspace", `{"file": "../outside.txt", "old": "a", "new": "x"}`, "outside"},
		{"denied path", `{"file": "secret/key.txt", "old": "a", "new": "x"}`, "denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := fourFilesRepo(t)
			ws.write("secret/key.txt", "a\n")
			ws.write("fixes.json", `{"edits": [{"file": "a.txt", "old": "broken", "new": "fixed"}, `+tt.last+`]}`)
			before := ws.head()
			engine, _ := ws.engine(applyFixesSheet("    commit_message: fixes\n"))
			outcome := mustRun(t, engine)
			if outcome.Status != rundir.StatusStopped || outcome.Reason != "edit_failed" && outcome.Reason != "refused" {
				t.Fatalf("outcome = %+v", outcome)
			}
			if got := ws.read("a.txt"); got != "state: broken\n" {
				t.Errorf("a.txt = %q: the first edit fits but must not be applied", got)
			}
			if ws.head() != before {
				t.Error("a commit was made")
			}
			if incident := readFile(t, outcome.Incident); !strings.Contains(incident, tt.want) || !strings.Contains(incident, "edit 2") {
				t.Errorf("incident:\n%s\nwant %q", incident, tt.want)
			}
		})
	}
}

func TestApplyFixesRejectsABadFixList(t *testing.T) {
	tests := []struct{ name, content, want string }{
		{"not json", "this is the verdict, not fixes", "not a valid fix list"},
		{"no edits", `{"edits": []}`, "at least one edit"},
		{"required field missing", `{"edits": [{"file": "a.txt", "old": "broken"}]}`, "new: required"},
		{"wrong type", `{"edits": [{"file": "a.txt", "old": 5, "new": "x"}]}`, "not a valid fix list"},
		{"too many edits", `{"edits": [` + strings.Repeat(`{"file": "a.txt", "old": "b", "new": "c"},`, 3) + `{"file": "a.txt", "old": "b", "new": "c"}]}`, "more than the limit of 3"},
		{"too big", `{"edits": [{"file": "a.txt", "old": "broken", "new": "` + strings.Repeat("x", 500) + `"}]}`, "over the limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := fourFilesRepo(t)
			ws.cfg.Limits.FixesPerRound, ws.cfg.Limits.FixBytes = 3, 400
			ws.write("fixes.json", tt.content)
			engine, _ := ws.engine(applyFixesSheet(""))
			outcome := mustRun(t, engine)
			if outcome.Reason != "edit_failed" {
				t.Fatalf("outcome = %+v", outcome)
			}
			if incident := readFile(t, outcome.Incident); !strings.Contains(incident, tt.want) {
				t.Errorf("incident:\n%s\nwant %q", incident, tt.want)
			}
			if ws.read("a.txt") != "state: broken\n" {
				t.Error("a file was changed")
			}
		})
	}
}

func TestApplyFixesRefusesAFileOverTheSizeLimit(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.cfg.Limits.FixesPerRound, ws.cfg.Limits.FixBytes = 20, 1000
	ws.write("big.txt", "broken "+strings.Repeat("x", 2000))
	ws.write("fixes.json", `{"edits": [{"file": "big.txt", "old": "broken", "new": "fixed"}]}`)
	engine, _ := ws.engine(applyFixesSheet(""))
	outcome := mustRun(t, engine)
	if incident := readFile(t, outcome.Incident); outcome.Reason != "edit_failed" || !strings.Contains(incident, "over the limit") {
		t.Errorf("outcome = %+v\n%s", outcome, incident)
	}
}

func TestApplyFixesUndoesTheEditsWhenVerifyFails(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", fourEdits)
	before := ws.head()
	engine, _ := ws.engine(applyFixesSheet(`    verify: {command: cat a.txt, expect: {contains: 'state: broken'}}
    commit_message: fixes
`))
	outcome := mustRun(t, engine)
	if outcome.Reason != "expect_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		if got := ws.read(name); got != "state: broken\n" {
			t.Errorf("%s = %q, the verify failed so the edits must be undone", name, got)
		}
	}
	if ws.head() != before {
		t.Error("a commit was made")
	}
}

func TestApplyFixesUndoesTheEditsWhenTheCommitFails(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", fourEdits)
	ws.write("a.txt", "state: broken\nstaged by someone else\n")
	ws.git("add", "a.txt") // the commit step refuses a named file that has staged changes
	engine, _ := ws.engine(applyFixesSheet("    commit_message: fixes\n"))
	outcome := mustRun(t, engine)
	if outcome.Reason != "commit_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := ws.read("a.txt") + ws.read("b.txt"); got != "state: broken\nstaged by someone else\nstate: broken\n" {
		t.Errorf("a.txt and b.txt = %q, the commit failed so the edits must be undone", got)
	}
}

func TestApplyFixesFollowsNoSymlinkOutOfTheWorkspace(t *testing.T) {
	ws := fourFilesRepo(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws.root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	ws.write("fixes.json", `{"edits": [{"file": "link.txt", "old": "broken", "new": "fixed"}]}`)
	engine, _ := ws.engine(applyFixesSheet(""))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusStopped {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got, _ := os.ReadFile(outside); string(got) != "broken\n" {
		t.Errorf("a file outside the workspace was changed: %q", got)
	}
}

func TestApplyFixesWithoutAFixListPasses(t *testing.T) {
	ws := newWorkspace(t)
	engine, _ := ws.engine("name: n\nsteps:\n  - id: apply\n    kind: apply_fixes\n")
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestApplyFixesFollowUpSheetIsNotSupportedYet(t *testing.T) {
	ws := newWorkspace(t)
	sheet, err := runsheet.Parse([]byte(applyFixesSheet("    then: next.yaml\n")), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Config: ws.cfg, Sheet: sheet}); err == nil || !strings.Contains(err.Error(), "`then`") {
		t.Errorf("New() error = %v", err)
	}
}
