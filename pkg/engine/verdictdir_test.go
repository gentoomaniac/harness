package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
