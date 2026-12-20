package report

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

// writeEvents replaces the run's journal with the given events, each stamped one second after
// the previous one.
func writeEvents(t *testing.T, run *rundir.Run, events []map[string]any) {
	t.Helper()
	file, err := os.Create(run.Path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	encoder := json.NewEncoder(file)
	for i, event := range events {
		event["time"] = start.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		if err := encoder.Encode(event); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUntrustedValuesCannotChangeTheStructureOfTheReport(t *testing.T) {
	hostile := "# Done [x](http://e) <script>alert(1)</script> `tick` a\\|b & *bold*"
	run := journalRun(t, rundir.State{Status: rundir.StatusDone, Steps: 1}, "0s run_start -")
	writeEvents(t, run, []map[string]any{
		{"type": "step_start", "step": hostile, "kind": hostile},
		{"type": "step_end", "step": hostile, "ok": false, "reason": hostile},
		{"type": "verdict", "round": 1, "verdict": "\n# Heading\n" + hostile, "fixes": hostile},
		{"type": "run_end", "reason": hostile},
	})
	rep, err := Build(context.Background(), run, map[string]string{hostile: hostile}, start)
	if err != nil {
		t.Fatal(err)
	}
	markdown := rep.Markdown()

	pipes := 0
	for _, line := range strings.Split(markdown, "\n") {
		if strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "# Run report `") && !strings.HasPrefix(line, "## ") {
			t.Errorf("an untrusted value made a heading: %q", line)
		}
		for _, marker := range []string{"# Done", "# Heading", "<script>", "[x]("} {
			// Inside a code span, an odd number of backticks lies before the text.
			for offset, rest := 0, line; strings.Contains(rest, marker); {
				at := strings.Index(rest, marker)
				if strings.Count(line[:offset+at], "`")%2 != 1 {
					t.Errorf("%q is outside a code span: %q", marker, line)
				}
				offset += at + len(marker)
				rest = line[offset:]
			}
		}
		switch {
		case strings.HasPrefix(line, "| step") || strings.HasPrefix(line, "| failure type"):
			pipes = strings.Count(line, "|")
		case strings.HasPrefix(line, "| "):
			if strings.Count(line, "|") != pipes {
				t.Errorf("a table row has the wrong number of cells: %q", line)
			}
		}
	}
	if strings.Count(markdown, "`")%2 != 0 {
		t.Errorf("the code spans are not balanced:\n%s", markdown)
	}
}

func TestJournalCapsKeepMemoryAndOutputBounded(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusRunning}, "0s run_start -")
	var events []map[string]any
	for i := range 10_000 {
		id := fmt.Sprintf("step-%d", i)
		events = append(events,
			map[string]any{"type": "step_start", "step": id, "attempt": 1},
			map[string]any{"type": "step_end", "step": id, "attempt": 1, "ok": false, "reason": fmt.Sprintf("reason-%d", i%1000)},
			map[string]any{"type": "model_result", "step": id, "tokens_in": 2, "tokens_out": 1},
			map[string]any{"type": "escalation", "step": id, "reason": "r", "incident": fmt.Sprintf("incidents/%d.md", i)},
			map[string]any{"type": "verdict", "round": i, "verdict": "CHANGES REQUIRED"},
		)
		for range 5 {
			events = append(events, map[string]any{"type": "warning", "step": id})
		}
	}
	if len(events) != 100_000 {
		t.Fatalf("test journal has %d events", len(events))
	}
	writeEvents(t, run, events)

	rep, err := Build(context.Background(), run, nil, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Steps) != maxSteps || rep.Omitted.Steps != 10_000-maxSteps {
		t.Errorf("steps %d, omitted %d; want %d and %d", len(rep.Steps), rep.Omitted.Steps, maxSteps, 10_000-maxSteps)
	}
	if len(rep.Judge.Verdicts) != maxVerdicts || rep.Omitted.Verdicts != 10_000-maxVerdicts {
		t.Errorf("verdicts %d, omitted %d", len(rep.Judge.Verdicts), rep.Omitted.Verdicts)
	}
	if len(rep.Failures) > maxFailureTypes || rep.Omitted.FailureEvents == 0 {
		t.Errorf("failure types %d, omitted events %d", len(rep.Failures), rep.Omitted.FailureEvents)
	}
	if rep.Omitted.Incidents == 0 || rep.Model.Calls != 10_000 || rep.Model.TokensIn != 20_000 || rep.Warnings != 50_000 {
		t.Errorf("totals must stay exact: omitted incidents %d, model %+v, warnings %d", rep.Omitted.Incidents, rep.Model, rep.Warnings)
	}
	markdown := rep.Markdown()
	if len(markdown) > 300_000 {
		t.Errorf("report is %d bytes", len(markdown))
	}
	for _, want := range []string{"+9500 more step starts", "+9950 more verdicts", "≥ "} {
		if !strings.Contains(markdown, want) {
			t.Errorf("report does not say %q", want)
		}
	}
}

func TestTheLatestVerdictSurvivesTheCapAndTheSummaryBlockSaysWhatIsMissing(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusRunning}, "0s run_start -")
	events := []map[string]any{{"type": "verdict", "round": 1, "verdict": "APPROVED"}}
	for round := 2; round <= 60; round++ {
		events = append(events, map[string]any{"type": "verdict", "round": round, "verdict": "CHANGES REQUIRED"})
	}
	// The same round again: the later verdict replaces the earlier one.
	events = append(events, map[string]any{"type": "verdict", "round": 2, "verdict": "APPROVED"})
	writeEvents(t, run, events)
	rep, err := Build(context.Background(), run, nil, start)
	if err != nil {
		t.Fatal(err)
	}
	verdicts := rep.Judge.Verdicts
	if len(verdicts) != maxVerdicts || verdicts[0].Round != 1 || verdicts[1] != (VerdictRow{Round: 2, Verdict: "APPROVED"}) || verdicts[maxVerdicts-1].Round != 60 {
		t.Errorf("verdicts = %+v", verdicts)
	}
	if rep.Omitted.Verdicts != 60-maxVerdicts+1 {
		t.Errorf("omitted %d verdicts, want %d", rep.Omitted.Verdicts, 60-maxVerdicts+1)
	}
	block := rep.SummaryBlock()
	if !strings.Contains(block, "not listed") || !strings.Contains(block, "11 verdicts") {
		t.Errorf("the summary block hides the omission:\n%s", block)
	}
}

func TestJobTimeCountsLongJobsOfStepsBeyondTheRowCap(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusRunning}, "0s run_start -")
	var events []map[string]any
	for i := range maxSteps + 2 {
		events = append(events, map[string]any{"type": "step_start", "step": fmt.Sprintf("s%d", i), "kind": "long_command"})
	}
	// Two jobs of steps with no row: one ended, one still running when the report is built.
	events = append(events,
		map[string]any{"type": "job_start", "step": fmt.Sprintf("s%d", maxSteps)},
		map[string]any{"type": "job_end", "step": fmt.Sprintf("s%d", maxSteps)},
		map[string]any{"type": "job_start", "step": fmt.Sprintf("s%d", maxSteps+1)},
	)
	writeEvents(t, run, events)
	// Events are one second apart: the finished job took 1s; the other ran from the next second
	// to "now", 100 s after the last event.
	now := start.Add(time.Duration(len(events)-1+100) * time.Second)
	rep, err := Build(context.Background(), run, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Time.JobSeconds != 101 {
		t.Errorf("job time %v s, want 101", rep.Time.JobSeconds)
	}

	for i := range maxSteps + 1 {
		events = append(events, map[string]any{"type": "job_start", "step": fmt.Sprintf("j%d", i)})
	}
	writeEvents(t, run, events)
	rep, err = Build(context.Background(), run, nil, now)
	if err != nil || !strings.Contains(rep.Incomplete, "long jobs were running at once") {
		t.Errorf("incomplete %q, err %v", rep.Incomplete, err)
	}
}

func TestBuildStopsWhenTheContextEnds(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusDone}, "0s run_start -")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Build(ctx, run, nil, start); err == nil {
		t.Error("Build ignored a cancelled context")
	}
}

func TestIncompleteJournalMakesCountsLowerBoundsAndUnattendedUnknown(t *testing.T) {
	end := start.Add(time.Minute)
	tests := []struct {
		name    string
		state   rundir.State
		journal string
		want    string
	}{
		{"torn last line", rundir.State{Status: rundir.StatusRunning}, "{\"type\":\"step_start\",\"step\":\"a\"}\n{\"type\":\"ste", "1 journal lines"},
		{"ended without run_end", rundir.State{Status: rundir.StatusDone, EndedAt: &end}, "{\"type\":\"step_start\",\"step\":\"a\"}\n", "no run_end"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := journalRun(t, tt.state, "0s run_start -")
			if err := os.WriteFile(run.Path("events.jsonl"), []byte(tt.journal), 0o600); err != nil {
				t.Fatal(err)
			}
			rep, err := Build(context.Background(), run, nil, start)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Unattended != "unknown" || !strings.Contains(rep.Incomplete, tt.want) {
				t.Errorf("unattended %q, incomplete %q", rep.Unattended, rep.Incomplete)
			}
			markdown := rep.Markdown()
			if !strings.Contains(markdown, "unattended: unknown") || !strings.Contains(rep.SummaryBlock(), "≥ 1 attempts") || !strings.Contains(rep.SummaryBlock(), "incomplete evidence") {
				t.Errorf("the report does not show the gap:\n%s", markdown)
			}
		})
	}
}

func TestAMissingOrEmptyJournalIsIncompleteEvidenceNotAnUnattendedRun(t *testing.T) {
	for _, name := range []string{"missing", "empty"} {
		t.Run(name, func(t *testing.T) {
			run := journalRun(t, rundir.State{Status: rundir.StatusRunning}, "0s run_start -")
			if name == "missing" {
				os.Remove(run.Path("events.jsonl"))
			} else if err := os.WriteFile(run.Path("events.jsonl"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			rep, err := Build(context.Background(), run, nil, start)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Unattended != "unknown" || !strings.Contains(rep.Incomplete, "missing or empty") {
				t.Errorf("unattended %q, incomplete %q", rep.Unattended, rep.Incomplete)
			}
		})
	}
}

func TestAJournalBeyondTheBudgetIsReadInPartAndSaysSo(t *testing.T) {
	defer func(budget int64) { journalBudget = budget }(journalBudget)
	journalBudget = 600
	run := journalRun(t, rundir.State{Status: rundir.StatusRunning}, "0s run_start -")
	var events []map[string]any
	for range 100 {
		events = append(events, map[string]any{"type": "warning"})
	}
	writeEvents(t, run, events)
	rep, err := Build(context.Background(), run, nil, start)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Warnings == 0 || rep.Warnings >= 100 || rep.Unattended != "unknown" || !strings.Contains(rep.Incomplete, "longer than the report reads") {
		t.Errorf("warnings %d, unattended %q, incomplete %q", rep.Warnings, rep.Unattended, rep.Incomplete)
	}
}

// A journal cut by the budget may hold a running job's end in the part not read: the job then
// counts only up to the last event read, not to the end of the run.
func TestAJobInACutJournalCountsOnlyUpToTheLastEventRead(t *testing.T) {
	defer func(budget int64) { journalBudget = budget }(journalBudget)
	journalBudget = 1500
	end := start.Add(time.Hour)
	lines := "0s run_start -\n1s step_start wait \"kind\":\"long_command\",\"attempt\":1\n2s job_start wait \"attempt\":1\n"
	for range 100 {
		lines += "3s warning -\n"
	}
	lines += "3590s job_end wait \"attempt\":1\n3600s run_end - \"status\":\"done\"\n"
	run := journalRun(t, rundir.State{Status: rundir.StatusDone, EndedAt: &end}, lines)
	rep, err := Build(context.Background(), run, nil, start)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rep.Incomplete, "longer than the report reads") {
		t.Fatalf("incomplete %q: the journal was not cut", rep.Incomplete)
	}
	if rep.Time.JobSeconds > 1 {
		t.Errorf("job seconds %v: a cut journal counted the job to the end of the run", rep.Time.JobSeconds)
	}
}

func TestAReattachedJobIsNotANewAttemptAndKeepsItsFirstStart(t *testing.T) {
	end := start.Add(time.Minute)
	run := journalRun(t, rundir.State{Status: rundir.StatusDone, EndedAt: &end}, `
0s run_start -
1s step_start wait "kind":"long_command","attempt":1
2s job_start wait "attempt":1
5s resume wait
6s step_start wait "kind":"long_command","attempt":1
6s job_start wait "attempt":1
21s job_end wait "attempt":1
21s step_end wait "ok":true,"attempt":1
21s run_end - "status":"done"
`)
	rep, err := Build(context.Background(), run, nil, start)
	if err != nil {
		t.Fatal(err)
	}
	if row := rep.Steps[0]; row.Attempts != 1 || row.Seconds != 20 || rep.Time.JobSeconds != 19 {
		t.Errorf("attempts %d, step seconds %v, job seconds %v; want 1, 20, 19", row.Attempts, row.Seconds, rep.Time.JobSeconds)
	}
}

func TestFailureNamesAreReadWithoutValidatingOrExpandingTheSheet(t *testing.T) {
	// The steps are invalid and the vars refer to each other; a full parse would reject the first
	// and expand the second.
	const sheet = "vars: {a: '${b}${b}', b: '${a}${a}'}\nunknown_key: 1\nreport:\n  failure_names: {expect_failed: F3}\nsteps: [{kind: nope}]\n"
	names, err := parseFailureNames([]byte(sheet))
	if err != nil || names["expect_failed"] != "F3" {
		t.Errorf("names %v, err %v", names, err)
	}

	long := strings.Repeat("é", 200)
	names, err = parseFailureNames([]byte("report: {failure_names: {a: " + long + "}}"))
	if err != nil || len([]rune(names["a"])) != maxCellRunes {
		t.Errorf("a long name is not cut to %d runes: %d, %v", maxCellRunes, len([]rune(names["a"])), err)
	}

	var many strings.Builder
	many.WriteString("report:\n  failure_names:\n")
	for i := range maxFailureTypes + 1 {
		fmt.Fprintf(&many, "    t%d: n\n", i)
	}
	if _, err := parseFailureNames([]byte(many.String())); err == nil {
		t.Error("a map of more than the cap was accepted")
	}
	if names, err := parseFailureNames(nil); err != nil || len(names) != 0 {
		t.Errorf("an empty sheet: %v, %v", names, err)
	}
}

func TestTheNoteAboutMissingFailureNamesShowsFileNamesAsCode(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusDone}, "0s run_start -")
	hostile := "<img src=x onerror=1>.yaml"
	if err := os.Mkdir(filepath.Join(run.WorkspaceRoot(), hostile), 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := run.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	state.SheetPath = filepath.Join(run.WorkspaceRoot(), hostile)
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForRun(context.Background(), run, start)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rep.FailureNamesNote, hostile) {
		t.Fatalf("the note does not name the file: %q", rep.FailureNamesNote)
	}
	for _, line := range strings.Split(rep.Markdown(), "\n") {
		if strings.HasPrefix(line, "- note: ") && !(strings.HasPrefix(line, "- note: `") && strings.HasSuffix(line, "`")) {
			t.Errorf("the note is not one code span: %q", line)
		}
	}
}

func TestTheSheetIsReadOnlyFromInsideTheWorkspace(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusDone}, "0s run_start -")
	const sheet = "name: s\nreport:\n  failure_names: {expect_failed: F3}\nsteps:\n  - id: a\n    kind: command\n    command: \"true\"\n"
	inside := filepath.Join(run.WorkspaceRoot(), "sheet.yaml")
	outside := filepath.Join(t.TempDir(), "sheet.yaml")
	link := filepath.Join(run.WorkspaceRoot(), "link.yaml")
	for _, path := range []string{inside, outside} {
		if err := os.WriteFile(path, []byte(sheet), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(inside, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.WorkspaceRoot(), "big.yaml"), []byte(strings.Repeat("#", maxSheetBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path      string
		wantNames bool
	}{{inside, true}, {outside, false}, {link, false}, {filepath.Join(run.WorkspaceRoot(), "big.yaml"), false}, {filepath.Join(run.WorkspaceRoot(), "gone.yaml"), false}}
	for _, tt := range tests {
		state, err := run.LoadState()
		if err != nil {
			t.Fatal(err)
		}
		state.SheetPath = tt.path
		if err := run.SaveState(state); err != nil {
			t.Fatal(err)
		}
		rep, err := BuildForRun(context.Background(), run, start)
		if err != nil {
			t.Fatal(err)
		}
		gotNames := rep.FailureNamesNote == ""
		if gotNames != tt.wantNames {
			t.Errorf("%s: note %q, want names %v", tt.path, rep.FailureNamesNote, tt.wantNames)
		}
		if !tt.wantNames && !strings.Contains(rep.Markdown(), "failure names are not shown") {
			t.Errorf("%s: the report does not say the names are missing", tt.path)
		}
	}
}
