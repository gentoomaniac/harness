package report

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

var start = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// journalRun makes a run with the given state and journal lines; each event is "seconds type
// step json-fields" so tests read like the journal.
func journalRun(t *testing.T, state rundir.State, journal string) *rundir.Run {
	t.Helper()
	run, err := rundir.Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	state.RunID, state.StartedAt = run.ID, start
	if err := run.SaveState(&state); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, entry := range strings.Split(strings.TrimSpace(journal), "\n") {
		parts := strings.SplitN(strings.TrimSpace(entry), " ", 4)
		seconds, err := time.ParseDuration(parts[0])
		if err != nil {
			t.Fatal(err)
		}
		fields := ""
		if len(parts) == 4 {
			fields = "," + parts[3]
		}
		lines = append(lines, `{"time":"`+start.Add(seconds).Format(time.RFC3339Nano)+`","type":"`+parts[1]+`","step":"`+parts[2]+`"`+fields+`}`)
	}
	if err := os.WriteFile(run.Path("events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return run
}

const journal = `
0s run_start -
1s step_start build "kind":"command"
3s step_end build "ok":true
3s step_start check "kind":"command"
5s command_end check "duration_ms":1500
5s step_end check "ok":false,"reason":"expect_failed"
5s triage check "decision":"retry"
5s retry check "retry":1
5s step_start check "kind":"command"
6s model_call check "tokens_in":100,"tokens_out":5,"model_ms":900
6s nudge check "nudge":1
7s model_result check "tokens_in":300,"tokens_out":20,"model_ms":1800
8s step_end check "ok":false,"reason":"expect_failed"
8s escalation check "reason":"expect_failed","incident":"incidents/01-check.md"
8s run_end - "status":"escalated","reason":"expect_failed","incident":"incidents/01-check.md"
`

func TestBuildCountsPerStepAndPerFailureType(t *testing.T) {
	end := start.Add(10 * time.Second)
	run := journalRun(t, rundir.State{Status: rundir.StatusEscalated, Steps: 4, EndedAt: &end, Parent: "20261220-090000"}, journal)

	rep, err := Build(context.Background(), run, map[string]string{"expect_failed": "F3"}, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	if rep.Running || rep.Unattended != "yes" || rep.Reason != "expect_failed" || rep.Time.WallSeconds != 10 {
		t.Errorf("header wrong: %+v", rep)
	}
	check := rep.Steps[1]
	want := StepRow{ID: "check", Kind: "command", Outcome: "failed", Reason: "expect_failed", Attempts: 2, Retries: 1, Triage: 1, Nudges: 1, ModelCalls: 1, TokensIn: 300, TokensOut: 20, Seconds: 5}
	if len(rep.Steps) != 2 || check != want {
		t.Errorf("steps = %+v, want check %+v", rep.Steps, want)
	}
	wantFailure := FailedRow{Type: "expect_failed", Name: "F3", Failures: 2, Retries: 1, Triage: 1, Escalations: 1, Incidents: 1}
	if len(rep.Failures) != 1 || rep.Failures[0] != wantFailure {
		t.Errorf("failures = %+v, want %+v", rep.Failures, wantFailure)
	}
	if rep.Model.Calls != 1 || rep.Model.Requests != 1 || rep.Model.TokensIn != 300 || rep.Time.ModelSeconds != 1.8 || rep.Time.JobSeconds != 1.5 {
		t.Errorf("model/time = %+v %+v", rep.Model, rep.Time)
	}

	markdown := rep.Markdown()
	for _, fragment := range []string{
		"# Run report `" + run.ID + "`", "- follows up run: `20261220-090000`", "| `check` | `command` | `failed (expect_failed)` | 2 | 1 | 1 | 1 | 300/20 | 5s |",
		"| `expect_failed` | `F3` | 2 | 1 | 1 | 1 | 1 |", "- steps: 1 of 4 passed, 3 attempts, 1 retries", "`F3 expect_failed` x2",
		"- run `" + run.ID + "`: `escalated` (`expect_failed`), unattended: yes",
	} {
		if !strings.Contains(markdown, fragment) {
			t.Errorf("report lacks %q:\n%s", fragment, markdown)
		}
	}
	if block := rep.SummaryBlock(); strings.Count(block, "\n") > 10 {
		t.Errorf("summary block is longer than ~10 lines:\n%s", block)
	}
}

func TestAResumeMakesTheRunAttendedAndARunningRunSaysSo(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusRunning}, `
0s run_start -
1s step_start wait "kind":"long_command"
1s job_start wait
2s resume wait
`)
	rep, err := Build(context.Background(), run, nil, start.Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Unattended != "no" || !rep.Running || rep.Time.WallSeconds != 30 || rep.Time.JobSeconds != 29 || rep.Steps[0].Outcome != "running" {
		t.Errorf("running report wrong: %+v", rep)
	}
	if markdown := rep.Markdown(); !strings.Contains(markdown, "has not ended") || !strings.Contains(markdown, "0 of 1+") {
		t.Errorf("a running run is not marked:\n%s", markdown)
	}
}

func TestUntrustedTextIsEscapedAndCapped(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusDone}, `
0s step_start `+"a\\u001b[31m|b"+` "kind":"command"
1s verdict x "round":1,"verdict":"`+strings.Repeat("v", 500)+`"
`)
	rep, err := Build(context.Background(), run, nil, start)
	if err != nil {
		t.Fatal(err)
	}
	markdown := rep.Markdown()
	if strings.ContainsRune(markdown, 0x1b) || strings.Contains(markdown, strings.Repeat("v", 100)) || !strings.Contains(markdown, "`a\\u001b[31m¦b`") {
		t.Errorf("text was not escaped and capped:\n%s", markdown)
	}
}

func TestWriteStoresReportMd(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusDone}, "0s run_start -")
	rep, err := Build(context.Background(), run, nil, start)
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(run, rep); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(run.Path("report.md")); err != nil || !strings.HasPrefix(string(content), "# Run report") {
		t.Errorf("report.md = %q, %v", content, err)
	}
}
