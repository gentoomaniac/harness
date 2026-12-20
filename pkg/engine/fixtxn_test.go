package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// loadTxn reads the transaction record of a judge round of the run.
func loadTxn(t *testing.T, run *rundir.Run, round int) fixTxn {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(run.Path("fixes", fmt.Sprintf("round-%d", round)), "txn.json"))
	if err != nil {
		t.Fatal(err)
	}
	var txn fixTxn
	if err := json.Unmarshal(data, &txn); err != nil {
		t.Fatal(err)
	}
	return txn
}

// fooRepo is a git workspace with a.txt saying "foo": the edit foo -> "foo bar" has a new text
// that contains the old one, so applying it twice gives "foo bar bar".
func fooRepo(t *testing.T) *workspace {
	t.Helper()
	ws := newWorkspace(t)
	ws.gitInit()
	ws.write("a.txt", "foo\n")
	ws.write("fixes.json", fixList("foo", "foo bar"))
	ws.git("add", "a.txt")
	ws.git("commit", "-q", "-m", "foo")
	return ws
}

const fooSheetExtra = "    verify: {command: cat a.txt, expect: {contains: '^foo bar$'}}\n    commit_message: Foo bar\n"

// crashAt runs the sheet until the transaction reaches stage, where the process "dies": the run
// returns the error without any cleanup, as a crash would.
func crashAt(t *testing.T, ws *workspace, stage string, beforeCrash func()) *rundir.Run {
	t.Helper()
	engine, run := ws.engine(applyFixesSheet(fooSheetExtra))
	engine.hooks.afterFixStage = func(got string) error {
		if got != stage {
			return nil
		}
		if beforeCrash != nil {
			beforeCrash()
		}
		return errCrash
	}
	if _, err := engine.Run(context.Background()); !errors.Is(err, errCrash) {
		t.Fatalf("the run did not crash at %q: %v", stage, err)
	}
	return run
}

func resumeFixes(t *testing.T, ws *workspace, run *rundir.Run) Outcome {
	t.Helper()
	outcome, err := ws.engineOn(run, applyFixesSheet(fooSheetExtra)).Resume(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

// A resume after a crash at any point of the transaction ends with the fix applied once and
// committed once; `foo` -> `foo bar` shows an edit applied twice.
func TestApplyFixesResumesAfterACrashAtEveryStage(t *testing.T) {
	stages := []struct {
		stage    string
		restored bool // the resume had to put the files back
	}{
		{"applying", true},
		{"wrote a.txt", true},
		{"applied", true},
		{"verified", true},
		{"committing", true},
		{"git commit", false}, // the commit exists: the resume recognises it by its trailer
		{"committed", false},
	}
	for _, tt := range stages {
		t.Run(tt.stage, func(t *testing.T) {
			ws := fooRepo(t)
			before := ws.head()
			run := crashAt(t, ws, tt.stage, nil)

			outcome := resumeFixes(t, ws, run)
			if outcome.Status != rundir.StatusDone {
				t.Fatalf("outcome = %+v", outcome)
			}
			if got := ws.read("a.txt"); got != "foo bar\n" {
				t.Errorf("a.txt = %q, want the edit applied exactly once", got)
			}
			if count := ws.git("rev-list", "--count", before+"..HEAD"); count != "1" {
				t.Errorf("%s commits, want 1", count)
			}
			if message := ws.git("log", "-1", "--format=%B"); !strings.Contains(message, "Harness-Run: "+run.ID+" round 0") {
				t.Errorf("the commit message lacks the trailer: %q", message)
			}
			if txn := loadTxn(t, run, 0); txn.Phase != fixCommitted || txn.Commit != ws.head() {
				t.Errorf("txn = %+v, head %s", txn, ws.head())
			}
			if warnings := countType(eventTypes(t, run), "warning"); (warnings == 1) != tt.restored {
				t.Errorf("%d warnings, restored = %v", warnings, tt.restored)
			}
		})
	}
}

// A crash after `git add` and before `git commit` leaves the index with the new content: the
// resume drops it, or the commit step would refuse the file as already staged.
func TestApplyFixesResumeUnstagesWhatAnInterruptedCommitLeft(t *testing.T) {
	ws := fooRepo(t)
	before := ws.head()
	run := crashAt(t, ws, "committing", func() { ws.git("add", "a.txt") })
	if outcome := resumeFixes(t, ws, run); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if count := ws.git("rev-list", "--count", before+"..HEAD"); count != "1" || ws.read("a.txt") != "foo bar\n" {
		t.Errorf("%s commits, a.txt = %q", count, ws.read("a.txt"))
	}
}

// The commit of the transaction is found in the history since HEAD was recorded, not only at
// HEAD: somebody may have committed on top of it before the resume.
func TestApplyFixesResumeFindsItsCommitBelowALaterOne(t *testing.T) {
	ws := fooRepo(t)
	before := ws.head()
	run := crashAt(t, ws, "git commit", func() { ws.git("commit", "-q", "--allow-empty", "-m", "someone else") })
	fixCommit := ws.git("rev-parse", "HEAD~1")
	if outcome := resumeFixes(t, ws, run); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if count := ws.git("rev-list", "--count", before+"..HEAD"); count != "2" || ws.read("a.txt") != "foo bar\n" {
		t.Errorf("%s commits (the fix and the later one), a.txt = %q", count, ws.read("a.txt"))
	}
	if txn := loadTxn(t, run, 0); txn.Phase != fixCommitted || txn.Commit != fixCommit {
		t.Errorf("txn = %+v, the fix commit is %s", txn, fixCommit)
	}
}

// HEAD moved and none of the new history is the transaction's: the commit may or may not have
// been made, and putting the files back could undo a committed fix. A person decides.
func TestApplyFixesResumeEscalatesWhenHeadMovedWithoutItsCommit(t *testing.T) {
	ws := fooRepo(t)
	run := crashAt(t, ws, "committing", func() { ws.git("commit", "-q", "--allow-empty", "-m", "someone else") })
	outcome := resumeFixes(t, ws, run)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != ReasonRecoveryRequired {
		t.Fatalf("outcome = %+v", outcome)
	}
	if ws.read("a.txt") != "foo bar\n" {
		t.Errorf("a.txt = %q: the files must stay as they are", ws.read("a.txt"))
	}
	if txn := loadTxn(t, run, 0); txn.Phase != fixCommitting {
		t.Errorf("phase = %s, the transaction must stay open", txn.Phase)
	}
}

// A commit can fail after it moved HEAD (here a hook that outlives the step's timeout): the
// step must find its commit and keep the files, not restore them under it.
func TestApplyFixesKeepsACommitThatGitReportedAsFailed(t *testing.T) {
	ws := fooRepo(t)
	ws.hook("post-commit", "sleep 5")
	before := ws.head()
	engine, run := ws.engine(applyFixesSheet(fooSheetExtra + "    timeout: 1s\n"))
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if count := ws.git("rev-list", "--count", before+"..HEAD"); count != "1" || ws.read("a.txt") != "foo bar\n" {
		t.Errorf("%s commits, a.txt = %q", count, ws.read("a.txt"))
	}
	if txn := loadTxn(t, run, 0); txn.Phase != fixCommitted || txn.Commit != ws.head() {
		t.Errorf("txn = %+v", txn)
	}
	if warnings := countType(eventTypes(t, run), "warning"); warnings != 1 {
		t.Errorf("%d warnings, want the one about the failed commit", warnings)
	}
}

// With the pending fixes of a verdict: the crash comes after the commit, the resume finishes the
// step and clears them, so the run does not end as fixes_not_applied.
func TestApplyFixesResumeAfterTheCommitClearsThePendingFixes(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	ws.submit(run, false, pageFixes)
	before := ws.head()

	crashing := ws.engineOn(run, judgeSheet)
	crashing.hooks.afterFixStage = func(stage string) error {
		if stage == "committed" {
			return errCrash
		}
		return nil
	}
	if _, err := crashing.Resume(context.Background()); !errors.Is(err, errCrash) {
		t.Fatalf("no crash: %v", err)
	}
	if loadState(t, run).PendingFixes == "" {
		t.Fatal("the fixes were cleared before the crash was survived")
	}
	if outcome := ws.resume(run); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if count := ws.git("rev-list", "--count", before+"..HEAD"); count != "1" || loadState(t, run).PendingFixes != "" {
		t.Errorf("%s commits, pending %q", count, loadState(t, run).PendingFixes)
	}
}

// A write that fails after its rename (the folder sync, a full disk) counts as written: the
// file is put back with the others.
func TestApplyFixesPutsBackAFileWhoseWriteFailedAfterTheRename(t *testing.T) {
	ws := fourFilesRepo(t)
	ws.write("fixes.json", fourEdits)
	before := ws.head()
	engine, run := ws.engine(applyFixesSheet("    commit_message: fixes\n"))
	engine.hooks.failFixWrite = func(rel string) error {
		if rel == "b.txt" {
			return errors.New("the disk is full")
		}
		return nil
	}
	outcome := mustRun(t, engine)
	if outcome.Reason != "edit_failed" || ws.head() != before {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		if got := ws.read(name); got != "state: broken\n" {
			t.Errorf("%s = %q: a.txt and b.txt were replaced and must be back", name, got)
		}
	}
	if txn := loadTxn(t, run, 0); txn.Phase != fixRolledBack {
		t.Errorf("phase = %s", txn.Phase)
	}
}

// When the files cannot be put back the step must not be retried or triaged into a second try
// on files nobody can vouch for: it escalates and names the backups. A resume after a person
// repaired the cause goes on.
func TestApplyFixesThatCannotPutTheFilesBackEscalatesAtOnce(t *testing.T) {
	ws := fooRepo(t)
	ws.addFlakyScript() // the first verify fails, later ones pass
	sheet := applyFixesSheet("    verify: {command: ./flaky.sh}\n    commit_message: Foo bar\n    on_fail: retry\n    retries: 3\n")
	engine, run := ws.engine(sheet)
	triager := &fakeTriager{decisions: []TriageDecision{{Decision: DecisionRetry}}}
	engine.triager = triager
	backup := filepath.Join(run.Path("fixes", "round-0"), "backup", "0")
	engine.hooks.afterFixStage = func(stage string) error {
		if stage == "applying" {
			return os.WriteFile(backup, []byte("not the original\n"), 0o600) // the backup is damaged
		}
		return nil
	}
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "recovery_required" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, filepath.Join(run.Path("fixes", "round-0"), "backup")) || !strings.Contains(incident, "checksum") {
		t.Errorf("incident lacks the backup folder and the cause:\n%s", incident)
	}
	if state := loadState(t, run); state.Counters["apply"].Attempts != 1 || state.Counters["apply"].Retries != 0 || triager.calls() != 0 {
		t.Errorf("counters %+v, triage calls %d: no retry, no triage", state.Counters["apply"], triager.calls())
	}
	if got := ws.read("a.txt"); got != "foo bar\n" {
		t.Errorf("a.txt = %q: the files are left as they are for the person", got)
	}

	// The person puts the original into the backup (here: the original content) and resumes.
	if err := os.WriteFile(backup, []byte("foo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outcome, err := ws.engineOn(run, sheet).Resume(context.Background())
	if err != nil || outcome.Status != rundir.StatusDone || ws.read("a.txt") != "foo bar\n" {
		t.Errorf("after the repair: %+v, %v, a.txt = %q", outcome, err, ws.read("a.txt"))
	}
}

func TestApplyFixesWithAnUnreadableTransactionRecordEscalates(t *testing.T) {
	ws := fooRepo(t)
	engine, run := ws.engine(applyFixesSheet(""))
	dir := run.Path("fixes", "round-0")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "txn.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	outcome := mustRun(t, engine)
	if outcome.Reason != "recovery_required" || outcome.Status != rundir.StatusEscalated {
		t.Errorf("outcome = %+v", outcome)
	}
	if ws.read("a.txt") != "foo\n" {
		t.Error("a file was changed although the record could not be read")
	}
}

func TestFixTransactionFilesAreAPrivateCopy(t *testing.T) {
	ws := fooRepo(t)
	if err := os.Chmod(filepath.Join(ws.root, "a.txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	engine, run := ws.engine(applyFixesSheet(fooSheetExtra))
	mustRun(t, engine)
	for _, path := range []string{run.Path("fixes", "round-0"), run.Path("fixes", "round-0", "backup")} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", path, info, err)
		}
	}
	for _, path := range []string{run.Path("fixes", "round-0", "txn.json"), run.Path("fixes", "round-0", "backup", "0")} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", path, info, err)
		}
	}
	if backup := readFile(t, run.Path("fixes", "round-0", "backup", "0")); backup != "foo\n" {
		t.Errorf("the backup holds %q, want the original", backup)
	}
}

// The names of the transaction folder and of its parents are fsynced before the first target is
// written, or a crash could lose the backups that the written file depends on.
func TestFixTransactionFoldersAreSyncedBeforeTheFirstWrite(t *testing.T) {
	ws := fooRepo(t)
	engine, run := ws.engine(applyFixesSheet(fooSheetExtra))
	var synced []string
	engine.hooks.afterDirSync = func(folder string) { synced = append(synced, folder) }
	engine.hooks.afterFixStage = func(stage string) error {
		if stage == "wrote a.txt" {
			want := []string{run.Path("fixes", "round-0"), run.Path("fixes"), run.Dir}
			if !slices.Equal(synced, want) {
				t.Errorf("synced before the first write: %v, want %v", synced, want)
			}
		}
		return nil
	}
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// The index is the person's too: a target somebody staged a change for is refused before
// anything is written, so the commit and the recovery never touch staged work that is not theirs.
func TestApplyFixesRefusesATargetWithStagedChanges(t *testing.T) {
	ws := fooRepo(t)
	ws.write("a.txt", "foo\nstaged by a person\n")
	ws.git("add", "a.txt")
	ws.write("a.txt", "foo\n")
	engine, run := ws.engine(applyFixesSheet(fooSheetExtra))
	outcome := mustRun(t, engine)
	if outcome.Reason != ReasonEditFailed || !strings.Contains(readFile(t, outcome.Incident), "staged changes") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if ws.read("a.txt") != "foo\n" || ws.git("diff", "--cached", "--name-only") != "a.txt" {
		t.Error("the file or the person's staged change was touched")
	}
	if _, err := os.Stat(run.Path("fixes", "round-0")); err == nil {
		t.Error("a transaction was started")
	}
}
