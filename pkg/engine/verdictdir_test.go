package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

func TestVerdictDirMovesTheVerdictIntoThePacket(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	ws.cfg.Judge.VerdictDir = "{packet}/verdicts/{run}-{round}"
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)

	want := filepath.Join(ws.root, "out", "my packet", "verdicts", run.ID+"-1")
	state := loadState(t, run)
	if state.JudgeWait.VerdictDir != want || state.JudgeWait.Dir != run.Path("judge", "round-1") {
		t.Fatalf("wait = %+v, want verdict dir %s and the request in the round folder", state.JudgeWait, want)
	}
	if _, err := os.Stat(filepath.Join(state.JudgeWait.Dir, "request.md")); err != nil {
		t.Error("request.md belongs in the round folder:", err)
	}
	if request := readFile(t, filepath.Join(state.JudgeWait.Dir, "request.md")); !strings.Contains(request, "decision into "+want) {
		t.Errorf("the request does not name the verdict folder:\n%s", request)
	}

	ws.submit(run, false, pageFixes)
	if got := readFile(t, filepath.Join(want, "verdict.md")); !strings.HasPrefix(got, "CHANGES REQUIRED\n") {
		t.Errorf("verdict.md = %q", got)
	}
	if outcome := ws.resume(run); outcome.Status != rundir.StatusDone || ws.read("page.txt") != "final\n" {
		t.Errorf("outcome = %+v, page %q", outcome, ws.read("page.txt"))
	}
}

func TestVerdictDirIsGivenToTheJudgeCommand(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeCall)
	ws.cfg.Judge.VerdictDir = "verdicts/{run}/round-{round}"
	ws.write("judge-says.md", "APPROVED\n")
	engine, run := ws.engine(judgeSheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if _, err := os.Stat(filepath.Join(ws.root, "verdicts", run.ID, "round-1", "verdict.md")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(run.Path("judge", "round-1"), "verdict.md")); err == nil {
		t.Error("the verdict went to the round folder")
	}
}

func TestVerdictDirOutsideTheWorkspaceIsRefused(t *testing.T) {
	tests := []string{"../elsewhere", "secret/verdicts"}
	for _, dir := range tests {
		t.Run(dir, func(t *testing.T) {
			ws := judgeWorkspace(t, config.JudgeModeStop)
			ws.cfg.Judge.VerdictDir = dir
			engine, run := ws.engine(judgeSheet)
			outcome := mustRun(t, engine)
			if outcome.Reason != "refused" || loadState(t, run).JudgeWait != nil {
				t.Errorf("outcome = %+v", outcome)
			}
			if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "judge.verdict_dir") {
				t.Errorf("incident:\n%s", incident)
			}
		})
	}
}

// A verdict that is a link, also one to a file inside the workspace, or a second name of a file
// does not count: the file must be what the judge wrote there.
func TestVerdictThatIsALinkIsRefused(t *testing.T) {
	tests := []struct {
		name string
		link func(target, verdict string) error
	}{
		{"symlink inside the workspace", os.Symlink},
		{"hard link", os.Link},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := judgeWorkspace(t, config.JudgeModeStop)
			engine, run := ws.engine(judgeSheet)
			mustRun(t, engine)
			target := ws.write("approved.md", "APPROVED\n")
			if err := tt.link(target, filepath.Join(run.Path("judge", "round-1"), "verdict.md")); err != nil {
				t.Fatal(err)
			}
			outcome := ws.resume(run)
			if outcome.Reason != "judge_failed" {
				t.Fatalf("outcome = %+v", outcome)
			}
			if loadState(t, run).JudgeWait == nil {
				t.Error("the wait must stay so the verdict can be given again")
			}
		})
	}
}

func TestFixListThatIsASymlinkIsRefused(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	round := run.Path("judge", "round-1")
	if err := os.WriteFile(filepath.Join(round, "verdict.md"), []byte("CHANGES REQUIRED\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ws.write("mine.json", pageFixes), filepath.Join(round, "fixes.json")); err != nil {
		t.Fatal(err)
	}
	if outcome := ws.resume(run); outcome.Reason != "judge_failed" {
		t.Errorf("outcome = %+v", outcome)
	}
}

// A verdict folder that is shared between rounds still holds the last round's answer: it is
// moved aside before the request is published, so it cannot be taken for the new round's.
func TestVerdictFilesFromBeforeTheRequestAreMovedAside(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	ws.cfg.Judge.VerdictDir = "verdicts"
	ws.write("verdicts/verdict.md", "APPROVED\nfrom an earlier round\n")
	ws.write("verdicts/fixes.json", pageFixes)
	engine, run := ws.engine(judgeSheet)
	outcome := mustRun(t, engine)
	if outcome.Reason != "awaiting_verdict" {
		t.Fatalf("outcome = %+v: the old verdict was taken for this round's", outcome)
	}
	stale := filepath.Join(run.Path("judge", "round-1"), "stale")
	if got := readFile(t, filepath.Join(stale, "verdict.md")); !strings.HasPrefix(got, "APPROVED\nfrom an earlier") {
		t.Errorf("stale/verdict.md = %q", got)
	}
	if got := readFile(t, filepath.Join(stale, "fixes.json")); got != pageFixes {
		t.Errorf("stale/fixes.json = %q", got)
	}
	for _, name := range []string{"verdict.md", "fixes.json"} {
		if _, err := os.Stat(filepath.Join(ws.root, "verdicts", name)); err == nil {
			t.Errorf("%s is still in the verdict folder", name)
		}
	}
	if outcome := ws.resume(run); outcome.Reason != "awaiting_verdict" {
		t.Errorf("resume without a new verdict: %+v", outcome)
	}
}

// A verdict file whose modification time is before the request (an old file moved into place, or
// a time set back) is not an answer to it; the wait stays, so the file can be written again.
func TestVerdictOlderThanTheRequestIsRefused(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	ws.submit(run, true, "")
	old := time.Now().Add(-time.Hour)
	verdict := filepath.Join(run.Path("judge", "round-1"), "verdict.md")
	if err := os.Chtimes(verdict, old, old); err != nil {
		t.Fatal(err)
	}
	outcome := ws.resume(run)
	if outcome.Reason != "judge_failed" || !strings.Contains(readFile(t, outcome.Incident), "older than what it answers") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if loadState(t, run).JudgeWait == nil {
		t.Error("the wait ended on a verdict that was not accepted")
	}
	now := time.Now()
	if err := os.Chtimes(verdict, now, now); err != nil {
		t.Fatal(err)
	}
	if outcome := ws.resume(run); outcome.Status != rundir.StatusDone {
		t.Errorf("a verdict written after the request: %+v", outcome)
	}
}

// A stale verdict.md that is a symlink must not decide what gets protected: protection follows
// the link, so it is set only after the stale files are moved aside, on the vacant paths the
// judge will write the new verdict to.
func TestFreshVerdictPathIsProtectedAfterAStaleLinkIsMovedAside(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	ws.cfg.Judge.VerdictDir = "verdicts"
	ws.write("elsewhere.md", "APPROVED\n")
	if err := os.MkdirAll(filepath.Join(ws.root, "verdicts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../elsewhere.md", filepath.Join(ws.root, "verdicts", "verdict.md")); err != nil {
		t.Fatal(err)
	}
	engine, _ := ws.engine(judgeSheet)
	if outcome := mustRun(t, engine); outcome.Reason != "awaiting_verdict" {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, name := range []string{"verdict.md", "fixes.json"} {
		if err := engine.guard.CheckUntrustedEdit(filepath.Join("verdicts", name)); err == nil {
			t.Errorf("verdicts/%s can be edited by a fix list", name)
		}
	}
}
