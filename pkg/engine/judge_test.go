package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// A fake packet command: it writes the summary a real one would and prints OK even when a line
// of the summary says FAIL (the packet-OK-but-check-FAIL case of acceptance test 3).
const fakePacket = `#!/bin/sh
mkdir -p "out/my packet"
echo "make check: PASS" > out/summary.txt
if [ -f packet-broken ]; then echo "validate: FAIL" >> out/summary.txt; else echo "validate: PASS" >> out/summary.txt; fi
if [ -f packet-fails ]; then echo "no packet today"; exit 1; fi
echo "OK packet built missing=[]"
`

// A fake judge command: it copies what judge-says.md and judge-fixes.json hold into the round
// folder and notes how many arguments it got (a path with a space must stay one argument).
const fakeJudge = `#!/bin/sh
echo "$# $1" > judge-args.txt
[ -f judge-exit ] && exit 1
[ -f judge-says.md ] && cp judge-says.md "$2/verdict.md"
[ -f judge-fixes.json ] && cp judge-fixes.json "$2/fixes.json"
exit 0
`

const judgeSheet = `
name: judge
steps:
  - id: judge
    kind: judge
    packet:
      command: ./packet.sh
      expect: {last_line: '^OK .* missing=\[\]$'}
    packet_path: out/my packet
    checks:
      - path: out/summary.txt
        contains: ['^make check: PASS$', '^validate: PASS$']
  - id: apply
    kind: apply_fixes
    verify: {command: cat page.txt, expect: {contains: 'final'}}
    commit_message: Apply the judge's fixes
  - id: after
    kind: command
    command: echo after
`

const pageFixes = `{"steps": [{"id": "title", "kind": "edit", "file": "page.txt", "old": "draft", "new": "final"}]}`

// judgeWorkspace is a git workspace with a page to fix, the fake packet and the fake judge.
func judgeWorkspace(t *testing.T, mode string) *workspace {
	t.Helper()
	ws := newWorkspace(t)
	ws.gitInit()
	ws.write("page.txt", "draft\n")
	ws.git("add", "page.txt")
	ws.git("commit", "-q", "-m", "page")
	for name, script := range map[string]string{"packet.sh": fakePacket, "judge.sh": fakeJudge} {
		if err := os.Chmod(ws.write(name, script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ws.cfg.Commands.Allow = append(ws.cfg.Commands.Allow, []string{"./packet.sh"}, []string{"./judge.sh", "*"})
	ws.cfg.Limits.JudgeRounds = 3
	ws.cfg.Judge = config.Judge{Mode: mode, Command: "./judge.sh {packet} {verdict_dir}"}
	return ws
}

// resume continues the run with a new engine, as `harness resume` does.
func (w *workspace) resume(run *rundir.Run) Outcome {
	w.t.Helper()
	outcome, err := w.engineOn(run, judgeSheet).Resume(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return outcome
}

func (w *workspace) submit(run *rundir.Run, approved bool, fixes string) {
	w.t.Helper()
	if _, err := SubmitVerdict(run, w.cfg, 0, approved, "because", []byte(fixes)); err != nil {
		w.t.Fatal(err)
	}
}

func packetRuns(t *testing.T, run *rundir.Run) int {
	t.Helper()
	events, err := run.ReadEvents()
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events {
		if event["type"] == "command" && event["command"] == "./packet.sh" {
			count++
		}
	}
	return count
}

func TestJudgeStopWritesTheRequestAndWaits(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "awaiting_verdict" || outcome.ExitCode() != 3 {
		t.Fatalf("outcome = %+v", outcome)
	}
	state := loadState(t, run)
	round := run.Path("judge", "round-1")
	if state.JudgeRound != 1 || state.JudgeWait == nil || state.JudgeWait.Dir != round || state.JudgeWait.StepID != "judge" {
		t.Fatalf("state = %+v, wait %+v", state, state.JudgeWait)
	}
	request := readFile(t, filepath.Join(round, "request.md"))
	for _, want := range []string{filepath.Join(ws.root, "out", "my packet"), "validate: PASS", "APPROVED or CHANGES REQUIRED", "harness resume " + run.ID} {
		if !strings.Contains(request, want) {
			t.Errorf("request.md lacks %q:\n%s", want, request)
		}
	}
	want := "waiting for a verdict in " + round + "; then harness resume " + run.ID
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, want) {
		t.Errorf("incident lacks %q:\n%s", want, incident)
	}
}

func TestJudgeStopApprovedVerdictLetsTheRunGoOn(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	before := ws.head()
	ws.submit(run, true, "")
	outcome := ws.resume(run)
	if outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	state := loadState(t, run)
	if state.JudgeWait != nil || state.PendingFixes != "" || state.JudgeRound != 1 {
		t.Errorf("state = %+v", state)
	}
	if ws.head() != before || ws.read("page.txt") != "draft\n" {
		t.Error("an approval has nothing to apply: apply_fixes must pass without a change")
	}
	if packetRuns(t, run) != 1 {
		t.Error("the packet was built again on resume")
	}
}

func TestJudgeStopChangesRequiredWithFixesRunsApplyFixes(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	before := ws.head()
	ws.submit(run, false, pageFixes)
	if outcome := ws.resume(run); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if ws.read("page.txt") != "final\n" {
		t.Error("the fix was not applied")
	}
	if count := ws.git("rev-list", "--count", before+"..HEAD"); count != "1" {
		t.Errorf("%s commits, want 1", count)
	}
	if state := loadState(t, run); state.PendingFixes != "" {
		t.Errorf("pending fixes = %q after they were applied", state.PendingFixes)
	}
	if verdict := readFile(t, filepath.Join(run.Path("judge", "round-1"), "verdict.md")); !strings.HasPrefix(verdict, "CHANGES REQUIRED\n") {
		t.Errorf("verdict.md = %q", verdict)
	}
}

func TestJudgeStopChangesRequiredWithoutFixesEscalates(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	ws.submit(run, false, "")
	outcome := ws.resume(run)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "judge_rejected" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if state := loadState(t, run); state.JudgeWait != nil {
		t.Error("a verdict that was read ends the wait")
	}
}

func TestJudgeStopResumeWithoutAVerdictWaitsAgainWithoutBuildingThePacket(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	for range 2 {
		if outcome := ws.resume(run); outcome.Reason != "awaiting_verdict" {
			t.Fatalf("outcome = %+v", outcome)
		}
	}
	if state := loadState(t, run); state.JudgeRound != 1 || packetRuns(t, run) != 1 {
		t.Errorf("round %d, packet runs %d: waiting must not start a round", state.JudgeRound, packetRuns(t, run))
	}
}

func TestJudgeStopUnusableVerdictKeepsTheWaitSoItCanBeCorrected(t *testing.T) {
	tests := []struct {
		name, verdict, fixes, want string
	}{
		{"unknown first line", "looks fine to me\n", "", "must start with APPROVED or CHANGES REQUIRED"},
		{"binary garbage", "\x00\x01\x02", "", "must start with"},
		{"fix list that is not json", "CHANGES REQUIRED\n", "not json", "not a valid fix list"},
		{"fix list without required fields", "CHANGES REQUIRED\n", `{"steps": [{"id": "a", "kind": "edit", "file": "page.txt"}]}`, "old: required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := judgeWorkspace(t, config.JudgeModeStop)
			engine, run := ws.engine(judgeSheet)
			mustRun(t, engine)
			round := run.Path("judge", "round-1")
			if err := os.WriteFile(filepath.Join(round, "verdict.md"), []byte(tt.verdict), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.fixes != "" {
				if err := os.WriteFile(filepath.Join(round, "fixes.json"), []byte(tt.fixes), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			outcome := ws.resume(run)
			if outcome.Reason != "judge_failed" {
				t.Fatalf("outcome = %+v", outcome)
			}
			if incident := readFile(t, outcome.Incident); !strings.Contains(incident, tt.want) {
				t.Errorf("incident lacks %q:\n%s", tt.want, incident)
			}
			if loadState(t, run).JudgeWait == nil {
				t.Fatal("the wait must stay")
			}
			if err := os.WriteFile(filepath.Join(round, "verdict.md"), []byte("APPROVED\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if outcome := ws.resume(run); outcome.Status != rundir.StatusDone {
				t.Errorf("after the correction: %+v", outcome)
			}
		})
	}
}

func TestSubmitVerdictRefusesWhatCannotBeUsed(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	tests := []struct {
		name     string
		approved bool
		fixes    string
		want     string
	}{
		{"fixes with an approval", true, pageFixes, "takes no fix list"},
		{"fix list that is not valid", false, `{"steps": []}`, "not a valid fix list"},
		{"fix list too long", false, `{"steps": [` + strings.Repeat(`{"id":"a","kind":"edit","file":"a","old":"x","new":"y"},`, 20) + `{"id":"a","kind":"edit","file":"a","old":"x","new":"y"}]}`, "more than the limit of 20"},
		{"fix list too big", false, `{"steps": [{"id":"a","kind":"edit","file":"a","old":"x","new":"` + strings.Repeat("y", 1<<20) + `"}]}`, "over the limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := SubmitVerdict(run, ws.cfg, 0, tt.approved, "", []byte(tt.fixes))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(run.Path("judge", "round-1"), "verdict.md")); err == nil {
		t.Error("a refused verdict left a file")
	}

	other, otherRun := ws.engine("name: n\nsteps:\n  - id: a\n    kind: command\n    command: echo hi\n")
	mustRun(t, other)
	if _, err := SubmitVerdict(otherRun, ws.cfg, 0, true, "", nil); err == nil || !strings.Contains(err.Error(), "does not wait for a verdict") {
		t.Errorf("error = %v", err)
	}
}

func TestSubmitVerdictRefusesAVerdictForAnotherRound(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	for _, round := range []int{2, -1} {
		if _, err := SubmitVerdict(run, ws.cfg, round, true, "", nil); err == nil || !strings.Contains(err.Error(), "waits for the verdict of judge round 1") {
			t.Errorf("round %d: error = %v", round, err)
		}
	}
	if _, err := os.Stat(filepath.Join(run.Path("judge", "round-1"), "verdict.md")); err == nil {
		t.Error("a verdict for another round was written")
	}
	if _, err := SubmitVerdict(run, ws.cfg, 1, true, "", nil); err != nil {
		t.Errorf("the verdict of the right round: %v", err)
	}
}

func TestSubmitVerdictDropsAnOlderFixList(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	ws.submit(run, false, pageFixes)
	ws.submit(run, false, "")
	if outcome := ws.resume(run); outcome.Reason != "judge_rejected" {
		t.Errorf("outcome = %+v: the fix list of the first submission must not go with the second verdict", outcome)
	}
}

// AT 3: the packet prints OK, but its summary says FAIL: the judge step escalates, whatever its
// on_fail, and no judge round starts.
func TestAT3AFailedCheckInThePacketEscalates(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	ws.write("packet-broken", "")
	engine, run := ws.engine(judgeSheet)
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "expect_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "validate: PASS") {
		t.Errorf("incident:\n%s", incident)
	}
	if state := loadState(t, run); state.JudgeRound != 0 || state.JudgeWait != nil {
		t.Errorf("state = %+v", state)
	}
}

func TestJudgeEscalatesWhenThePacketCommandFailsEvenWithRetries(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	ws.write("packet-fails", "")
	sheet := strings.Replace(judgeSheet, "    kind: judge\n", "    kind: judge\n    on_fail: retry\n    retries: 2\n", 1)
	engine, run := ws.engine(sheet)
	triager := &fakeTriager{}
	engine.triager = triager
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "expect_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if loadState(t, run).Counters["judge"].Attempts != 1 || triager.calls() != 0 {
		t.Error("a judge step is not retried and not triaged")
	}
}

func TestJudgeRoundLimit(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	ws.cfg.Limits.JudgeRounds = 1
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	ws.submit(run, false, "") // round 1 asks for changes and gives none
	if outcome := ws.resume(run); outcome.Reason != "judge_rejected" {
		t.Fatalf("outcome = %+v", outcome)
	}
	// Resuming starts the judge step again: a second round, which the limit does not allow.
	outcome := ws.resume(run)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "judge_rounds_exhausted" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if _, err := os.Stat(run.Path("judge", "round-2")); err == nil {
		t.Error("a round beyond the limit got a folder")
	}
}

func TestJudgeRoundsHaveFoldersOfTheirOwn(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	ws.submit(run, false, "")
	ws.resume(run) // judge_rejected
	if outcome := ws.resume(run); outcome.Reason != "awaiting_verdict" {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, round := range []string{"round-1", "round-2"} {
		if _, err := os.Stat(filepath.Join(run.Path("judge", round), "request.md")); err != nil {
			t.Errorf("%s: %v", round, err)
		}
	}
	if state := loadState(t, run); state.JudgeRound != 2 || state.JudgeWait.Round != 2 {
		t.Errorf("state = %+v", state)
	}
}

func TestJudgeCallRunsTheJudgeCommand(t *testing.T) {
	tests := []struct {
		name, verdict, fixes string
		want                 rundir.Status
		reason               string
		page                 string
	}{
		{"approved", "APPROVED\n", "", rundir.StatusDone, "", "draft\n"},
		{"changes required with fixes", "changes required\nplease\n", pageFixes, rundir.StatusDone, "", "final\n"},
		{"changes required without fixes", "CHANGES REQUIRED\n", "", rundir.StatusEscalated, "judge_rejected", "draft\n"},
		{"garbage", "I think it is fine.\n", "", rundir.StatusEscalated, "judge_failed", "draft\n"},
		{"bad fix list", "CHANGES REQUIRED\n", `{"steps": "all of them"}`, rundir.StatusEscalated, "judge_failed", "draft\n"},
		{"no verdict written", "", "", rundir.StatusEscalated, "judge_failed", "draft\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := judgeWorkspace(t, config.JudgeModeCall)
			if tt.verdict != "" {
				ws.write("judge-says.md", tt.verdict)
			}
			if tt.fixes != "" {
				ws.write("judge-fixes.json", tt.fixes)
			}
			engine, run := ws.engine(judgeSheet)
			outcome := mustRun(t, engine)
			if outcome.Status != tt.want || outcome.Reason != tt.reason {
				t.Fatalf("outcome = %+v", outcome)
			}
			if got := ws.read("page.txt"); got != tt.page {
				t.Errorf("page.txt = %q", got)
			}
			if got := ws.read("judge-args.txt"); got != "2 "+filepath.Join(ws.root, "out", "my packet")+"\n" {
				t.Errorf("the judge got %q: each placeholder must stay one argument", got)
			}
			if loadState(t, run).JudgeWait != nil {
				t.Error("judge mode call never waits")
			}
		})
	}
}

func TestJudgeCallFailingCommandEscalates(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeCall)
	ws.write("judge-exit", "")
	ws.write("judge-says.md", "APPROVED\n") // written before the command fails: not believed
	engine, _ := ws.engine(judgeSheet)
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "judge_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "exited with code 1") {
		t.Errorf("incident:\n%s", incident)
	}
}

func TestJudgeCallCommandMustBeAllowed(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeCall)
	ws.cfg.Judge.Command = "./other.sh {packet} {verdict_dir}"
	engine, _ := ws.engine(judgeSheet)
	if outcome := mustRun(t, engine); outcome.Reason != "refused" || outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestJudgeVerdictIsReadThroughTheGuard(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeSheet)
	mustRun(t, engine)
	round := run.Path("judge", "round-1")
	outside := filepath.Join(t.TempDir(), "verdict.md")
	if err := os.WriteFile(outside, []byte("APPROVED\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(round, "verdict.md")); err != nil {
		t.Fatal(err)
	}
	if outcome := ws.resume(run); outcome.Reason != "judge_failed" {
		t.Errorf("outcome = %+v: a verdict that links out of the workspace must not count", outcome)
	}
}

func TestJudgeStepsAppearInThePlan(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeCall)
	engine, _ := ws.engine(judgeSheet)
	plan, err := engine.Plan()
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan[0].Actions, "\n") + "\n" + strings.Join(plan[1].Actions, "\n")
	for _, want := range []string{"packet: ./packet.sh", "judge: ./judge.sh {packet} {verdict_dir}", "the last judge verdict", "commit the files that changed"} {
		if !strings.Contains(joined, want) {
			t.Errorf("plan lacks %q:\n%s", want, joined)
		}
	}
}
