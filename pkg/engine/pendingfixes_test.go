package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// judgeBlock is the judge step of judgeSheet, without the steps after it.
var judgeBlock = judgeSheet[:strings.Index(judgeSheet, "  - id: apply")]

func TestRunWithUnappliedFixesDoesNotEndDone(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeCall)
	ws.write("judge-says.md", "CHANGES REQUIRED\n")
	ws.write("judge-fixes.json", pageFixes)
	engine, run := ws.engine(judgeBlock) // no apply_fixes step
	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusEscalated || outcome.Reason != "fixes_not_applied" || outcome.ExitCode() != 3 {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "no apply_fixes step applied them") {
		t.Errorf("incident:\n%s", incident)
	}
	if loadState(t, run).PendingFixes == "" || ws.read("page.txt") != "draft\n" {
		t.Error("the fix list must stay pending and nothing be applied")
	}
}

func TestNoNewRoundWhileFixesArePending(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeCall)
	ws.write("judge-says.md", "CHANGES REQUIRED\n")
	ws.write("judge-fixes.json", pageFixes)
	second := strings.Replace(judgeBlock[strings.Index(judgeBlock, "  - id: judge"):], "id: judge", "id: judge-again", 1)
	engine, run := ws.engine(judgeBlock + second) // judge, judge: nothing applies the fixes in between
	outcome := mustRun(t, engine)
	if outcome.Reason != "fixes_not_applied" || outcome.Status != rundir.StatusEscalated {
		t.Fatalf("outcome = %+v", outcome)
	}
	if state := loadState(t, run); state.JudgeRound != 1 || packetRuns(t, run) != 1 {
		t.Errorf("round %d, packet runs %d: the second judge step must not start a round", state.JudgeRound, packetRuns(t, run))
	}
}

func TestApprovedVerdictIgnoresAFixListWithAWarning(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeCall)
	ws.write("judge-says.md", "APPROVED\n")
	ws.write("judge-fixes.json", pageFixes)
	engine, run := ws.engine(judgeSheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if ws.read("page.txt") != "draft\n" || loadState(t, run).PendingFixes != "" {
		t.Error("the fix list that came with an approval must be ignored")
	}
	if types := eventTypes(t, run); countType(types, "warning") != 1 {
		t.Errorf("events = %v", types)
	}
}

func TestSubmitVerdictIsRefusedAfterTheRunMovedOn(t *testing.T) {
	ws := judgeWorkspace(t, config.JudgeModeStop)
	engine, run := ws.engine(judgeBlock)
	mustRun(t, engine)
	ws.submit(run, false, pageFixes)
	if outcome, err := ws.engineOn(run, judgeBlock).Resume(context.Background()); err != nil || outcome.Reason != "fixes_not_applied" {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if _, err := SubmitVerdict(run, ws.cfg, 0, true, "", nil); err == nil || !strings.Contains(err.Error(), "does not wait") {
		t.Errorf("error = %v: a verdict is accepted only for a round that waits", err)
	}
}
