package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/rundir"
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

const fourEdits = `{"steps": [
	{"id": "a", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed", "reason": "a"},
	{"id": "b", "kind": "edit", "file": "b.txt", "old": "broken", "new": "fixed"},
	{"id": "c", "kind": "edit", "file": "c.txt", "old": "state: broken", "new": "state: fixed"},
	{"id": "d", "kind": "edit", "file": "d.txt", "old": "broken", "new": "fixed", "confidence": "high"}
], "judge": "ignored"}`

// fixList is a fix list of exact edits on a.txt, one step per old/new pair.
func fixList(pairs ...string) string {
	var steps []string
	for i := 0; i < len(pairs); i += 2 {
		steps = append(steps, `{"id": "s`+string(rune('a'+i/2))+`", "kind": "edit", "file": "a.txt", "old": "`+pairs[i]+`", "new": "`+pairs[i+1]+`"}`)
	}
	return `{"steps": [` + strings.Join(steps, ",") + `]}`
}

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
	if message := ws.git("log", "-1", "--format=%B"); message != "Apply the judge's fixes\n\nHarness-Run: "+run.ID+" round 0" {
		t.Errorf("the commit message = %q", message)
	}
	if files := ws.git("show", "--name-only", "--format=", "HEAD"); files != "a.txt\nb.txt\nc.txt\nd.txt" {
		t.Errorf("the commit holds %q", files)
	}
	if types := eventTypes(t, run); countType(types, "fixes_applied") != 1 {
		t.Errorf("events = %v", types)
	}
}

func TestApplyFixesCommitMessageComesFromTheListThenTheStepThenADefault(t *testing.T) {
	tests := []struct {
		name, list, extra, want string
	}{
		{"the list's own", `{"steps": [{"id": "a", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"}], "commit_message": "From the list"}`, "    commit_message: From the step\n", "From the list"},
		{"the step's", `{"steps": [{"id": "a", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"}]}`, "    commit_message: From the step\n", "From the step"},
		{"the default", `{"steps": [{"id": "a", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"}]}`, "", "Apply the judge's fixes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := fourFilesRepo(t)
			ws.write("fixes.json", tt.list)
			engine, _ := ws.engine(applyFixesSheet(tt.extra))
			if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
				t.Fatalf("outcome = %+v", outcome)
			}
			if subject := ws.git("log", "-1", "--format=%s"); subject != tt.want {
				t.Errorf("subject = %q, want %q", subject, tt.want)
			}
		})
	}
}

func TestApplyFixesCommitsOnlyFilesWhoseEditsDoNotCancelOut(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", `{"steps": [
		{"id": "away", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"},
		{"id": "back", "kind": "edit", "file": "a.txt", "old": "fixed", "new": "broken"},
		{"id": "real", "kind": "edit", "file": "b.txt", "old": "broken", "new": "fixed"}
	]}`)
	before := ws.head()
	engine, _ := ws.engine(applyFixesSheet(""))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if files := ws.git("show", "--name-only", "--format=", "HEAD"); files != "b.txt" || ws.git("rev-list", "--count", before+"..HEAD") != "1" {
		t.Errorf("the commit holds %q: a.txt ends as it began and must stay out", files)
	}
}

func TestApplyFixesThatChangeNothingMakeNoCommit(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", fixList("broken", "fixed", "fixed", "broken"))
	before := ws.head()
	engine, run := ws.engine(applyFixesSheet(""))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone || ws.head() != before {
		t.Fatalf("outcome = %+v, head moved: %v", outcome, ws.head() != before)
	}
	if txn := loadTxn(t, run, 0); txn.Phase != fixCommitted || len(txn.Changed) != 0 {
		t.Errorf("txn = %+v", txn)
	}
}

func TestApplyFixesChangesNothingWhenOneEditDoesNotApply(t *testing.T) {
	tests := []struct {
		name, last, want string
	}{
		{"old text missing", `"file": "d.txt", "old": "absent", "new": "x"`, "occurs 0 times"},
		{"old text twice", `"file": "d.txt", "old": "t", "new": "x"`, "occurs 2 times"},
		{"file missing", `"file": "nope.txt", "old": "a", "new": "x"`, "no such file"},
		{"outside the workspace", `"file": "../outside.txt", "old": "a", "new": "x"`, "outside"},
		{"denied path", `"file": "secret/key.txt", "old": "a", "new": "x"`, "denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := fourFilesRepo(t)
			ws.write("secret/key.txt", "a\n")
			ws.write("fixes.json", `{"steps": [{"id": "a", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"}, {"id": "b", "kind": "edit", `+tt.last+`}]}`)
			before := ws.head()
			engine, _ := ws.engine(applyFixesSheet("    commit_message: fixes\n"))
			outcome := mustRun(t, engine)
			if outcome.Status != rundir.StatusStopped || outcome.Reason != "edit_failed" {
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
		{"no steps", `{"steps": []}`, "at least one step"},
		{"required field missing", `{"steps": [{"id": "a", "kind": "edit", "file": "a.txt", "old": "broken"}]}`, "new: required"},
		{"wrong type", `{"steps": [{"id": "a", "kind": "edit", "file": "a.txt", "old": 5, "new": "x"}]}`, "not a valid fix list"},
		{"a kind that runs commands", `{"steps": [{"id": "a", "kind": "command", "command": "echo hi"}]}`, "is not allowed here"},
		{"too many steps", `{"steps": [` + strings.Repeat(`{"id": "x", "kind": "edit", "file": "a.txt", "old": "b", "new": "c"},`, 3) + `{"id": "y", "kind": "edit", "file": "a.txt", "old": "b", "new": "c"}]}`, "more than the limit of 3"},
		{"too big", `{"steps": [{"id": "a", "kind": "edit", "file": "a.txt", "old": "broken", "new": "` + strings.Repeat("x", 500) + `"}]}`, "over the limit"},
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
	ws.write("fixes.json", `{"steps": [{"id": "a", "kind": "edit", "file": "big.txt", "old": "broken", "new": "fixed"}]}`)
	engine, _ := ws.engine(applyFixesSheet(""))
	outcome := mustRun(t, engine)
	if incident := readFile(t, outcome.Incident); outcome.Reason != "edit_failed" || !strings.Contains(incident, "over the limit") {
		t.Errorf("outcome = %+v\n%s", outcome, incident)
	}
}

func TestApplyFixesPutsTheFilesBackWhenAVerifyFails(t *testing.T) {
	tests := []struct {
		name, list, extra string
	}{
		{"the step's verify", fourEdits, "    verify: {command: cat a.txt, expect: {contains: 'state: broken'}}\n"},
		{"the verify of one fix step", `{"steps": [
			{"id": "a", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"},
			{"id": "b", "kind": "edit", "file": "b.txt", "old": "broken", "new": "fixed", "verify": {"command": "cat b.txt", "expect": {"contains": "broken"}}}
		]}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := fourFilesRepo(t)
			ws.write("fixes.json", tt.list)
			before := ws.head()
			engine, run := ws.engine(applyFixesSheet(tt.extra + "    commit_message: fixes\n"))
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
			if txn := loadTxn(t, run, 0); txn.Phase != fixRolledBack {
				t.Errorf("phase = %s", txn.Phase)
			}
		})
	}
}

func TestApplyFixesPutsTheFilesBackWhenTheCommitFails(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", fourEdits)
	ws.failCommits()
	engine, _ := ws.engine(applyFixesSheet("    commit_message: fixes\n"))
	outcome := mustRun(t, engine)
	if outcome.Reason != "commit_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := ws.read("a.txt") + ws.read("b.txt"); got != "state: broken\nstate: broken\n" {
		t.Errorf("a.txt and b.txt = %q, the commit failed so the edits must be undone", got)
	}
}

// failCommits makes every commit of the workspace's repository fail before it moves HEAD: it
// must be signed, and the signing program fails. (A pre-commit hook would do it too, but the
// harness's git ignores hooks.)
func (w *workspace) failCommits() {
	w.t.Helper()
	w.git("config", "commit.gpgsign", "true")
	w.git("config", "gpg.program", "false")
}

// slowCommits makes `git commit` take five seconds after it has made its commit, as a hook
// that outlives the step's timeout would: a wrapper first in PATH runs the real git and then
// sleeps. (The harness's git ignores hooks, so a post-commit hook no longer does it.)
func (w *workspace) slowCommits() {
	w.t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		w.t.Fatal(err)
	}
	bin := w.t.TempDir()
	wrapper := "#!/bin/sh\n'" + realGit + "' \"$@\"\nstatus=$?\n[ \"$1\" = commit ] && sleep 5\nexit $status\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		w.t.Fatal(err)
	}
	w.t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestApplyFixesKeepsTheModeOfARestoredFile(t *testing.T) {
	ws := fourFilesRepo(t)
	if err := os.Chmod(filepath.Join(ws.root, "a.txt"), 0o750); err != nil {
		t.Fatal(err)
	}
	ws.git("add", "a.txt")
	ws.git("commit", "-q", "-m", "mode")
	ws.write("fixes.json", fourEdits)
	engine, _ := ws.engine(applyFixesSheet("    verify: {command: cat a.txt, expect: {contains: nothing like this}}\n"))
	mustRun(t, engine)
	if info, err := os.Stat(filepath.Join(ws.root, "a.txt")); err != nil || info.Mode().Perm() != 0o750 || ws.read("a.txt") != "state: broken\n" {
		t.Errorf("a.txt: %v, %v, %q", info, err, ws.read("a.txt"))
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
	ws.write("fixes.json", `{"steps": [{"id": "a", "kind": "edit", "file": "link.txt", "old": "broken", "new": "fixed"}]}`)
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

// A fix list may hold steps for the model. They run through the same agent as an
// edit_from_words step of a sheet, with their own verify, inside the same transaction.
func TestApplyFixesRunsEditFromWordsStepsWithTheModel(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", `{"steps": [
		{"id": "exact", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"},
		{"id": "words", "kind": "edit_from_words", "instruction": "Fix b.txt", "files": ["b.txt"],
		 "verify": {"command": "cat b.txt", "expect": {"contains": "fixed"}}}
	]}`)
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	replay := model.NewReplay(
		model.ToolResponse("edit", `{"file":"b.txt","old":"broken","new":"fixed"}`),
		model.ToolResponse("finish_step", `{"step_id":"apply-words","decision":"done","result_line":"ok","notes":"n"}`))
	engine, _ := ws.engine(applyFixesSheet("    commit_message: both\n"), func(o *Options) { o.Model = replay })
	before := ws.head()
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if files := ws.git("show", "--name-only", "--format=", "HEAD"); files != "a.txt\nb.txt" || ws.git("rev-list", "--count", before+"..HEAD") != "1" {
		t.Errorf("the commit holds %q", files)
	}
}

func TestApplyFixesPutsBackTheExactEditsWhenTheModelStepFails(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", `{"steps": [
		{"id": "exact", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"},
		{"id": "words", "kind": "edit_from_words", "instruction": "Fix b.txt", "files": ["b.txt"],
		 "verify": {"command": "cat b.txt", "expect": {"contains": "fixed"}}}
	]}`)
	ws.cfg.Limits.Nudges, ws.cfg.Limits.ToolRounds = 2, 12
	replay := model.NewReplay( // the model "fixes" b.txt to the wrong thing; verify catches it
		model.ToolResponse("edit", `{"file":"b.txt","old":"broken","new":"worse"}`),
		model.ToolResponse("finish_step", `{"step_id":"apply-words","decision":"done","result_line":"ok","notes":"n"}`))
	engine, _ := ws.engine(applyFixesSheet(""), func(o *Options) { o.Model = replay })
	outcome := mustRun(t, engine)
	if outcome.Reason != "expect_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := ws.read("a.txt") + ws.read("b.txt"); got != "state: broken\nstate: broken\n" {
		t.Errorf("a.txt and b.txt = %q", got)
	}
}

func TestApplyFixesWithModelStepsNeedsAModel(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", `{"steps": [{"id": "words", "kind": "edit_from_words", "instruction": "Fix b.txt", "files": ["b.txt"],
		"verify": {"command": "cat b.txt"}}]}`)
	engine, _ := ws.engine(applyFixesSheet(""))
	outcome := mustRun(t, engine)
	if incident := readFile(t, outcome.Incident); outcome.Reason != "edit_failed" || !strings.Contains(incident, "no model is configured") {
		t.Errorf("outcome = %+v\n%s", outcome, incident)
	}
}
