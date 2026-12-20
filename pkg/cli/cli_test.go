package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

func TestParseVars(t *testing.T) {
	got, err := ParseVars([]string{"a=1", "b=x=y", "a=2", "c="})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "2", "b": "x=y", "c": ""}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("vars = %v, want %v", got, want)
	}
	for _, bad := range []string{"novalue", "=x", ""} {
		if _, err := ParseVars([]string{bad}); err == nil {
			t.Errorf("ParseVars(%q) did not fail", bad)
		}
	}
}

func TestFormatEvent(t *testing.T) {
	stamp := time.Date(2026, 12, 19, 10, 30, 5, 0, time.UTC)
	clock := stamp.Local().Format(time.TimeOnly)
	tests := []struct {
		name  string
		event map[string]any
		want  string
	}{
		{"run start", map[string]any{"type": "run_start", "sheet": "/p/s.yaml", "steps": 3.0}, "run started: /p/s.yaml (3 steps)"},
		{"step start", map[string]any{"type": "step_start", "step": "build", "attempt": 2.0, "kind": "command"}, "[build] attempt 2 (command)"},
		{"command end", map[string]any{"type": "command_end", "step": "build", "exit": 1.0, "last_line": "boom"}, `[build]   exit 1, last line "boom"`},
		{"expect failed", map[string]any{"type": "expect", "step": "build", "passed": false, "failures": []any{"a", "b"}}, "[build]   expect failed: a; b"},
		{"step failed", map[string]any{"type": "step_end", "step": "build", "ok": false, "reason": "timeout"}, "[build] failed: timeout"},
		{"job status", map[string]any{"type": "job_status", "step": "run", "verdict": "pending", "last_line": "STATUS 3/11"}, `[run]   job status pending: "STATUS 3/11"`},
		{"triage fix", map[string]any{"type": "triage", "step": "build", "decision": "fix", "fix_id": "clean", "notes": "stale\nobjects"}, "[build]   triage: fix clean (stale; objects)"},
		{"model call", map[string]any{"type": "model_call", "step": "build", "role": "triage", "n": 1.0, "tool_calls": 1.0, "tokens_in": 120.0, "tokens_out": 9.0, "model_ms": 850.0}, "[build]   model call 1 (triage): 1 tool calls, 120 tokens in, 9 out, 850 ms"},
		{"mcp call", map[string]any{"type": "mcp_call", "step": "build", "tool": "docs.search", "ok": true, "ms": 12.0, "bytes": 300.0}, "[build]   MCP call docs.search: ok, 12 ms, 300 bytes"},
		{"nudge", map[string]any{"type": "nudge", "step": "build", "nudge": 1.0, "of": 2.0, "why": "you answered with text"}, "[build]   nudge 1 of 2: you answered with text"},
		{"model result", map[string]any{"type": "model_result", "step": "build", "role": "triage", "outcome": "finished", "decision": "retry", "nudges": 1.0, "tool_rounds": 0.0}, "[build]   model result (triage): finished, decision retry, 1 nudges, 0 tool rounds"},
		{"escape sequences in a model note", map[string]any{"type": "triage", "step": "build", "decision": "retry", "notes": "x\x1b[2Jy"}, `[build]   triage: retry (x\u001b[2Jy)`},
		{"escape sequences in a command's last line", map[string]any{"type": "job_status", "step": "run", "verdict": "pending", "last_line": "a\rb\u202ec"}, `[run]   job status pending: "a\rb\u202ec"`},
		{"escape sequences in the fields of an unknown event", map[string]any{"type": "odd", "x": "a\x1bb"}, `odd x=a\u001bb`},
		{"judge round", map[string]any{"type": "judge_round", "step": "judge", "round": 1.0, "mode": "stop", "dir": "/r/judge/round-1"}, "[judge]   judge round 1 (mode stop): /r/judge/round-1"},
		{"verdict", map[string]any{"type": "verdict", "step": "judge", "round": 1.0, "verdict": "CHANGES REQUIRED"}, "[judge]   verdict of round 1: CHANGES REQUIRED"},
		{"fixes applied", map[string]any{"type": "fixes_applied", "step": "apply", "edits": 4.0, "files": []any{"/w/a", "/w/b"}}, "[apply]   applied 4 edits to 2 files"},
		{"run end", map[string]any{"type": "run_end", "status": "stopped", "reason": "expect_failed"}, "run ended: stopped (expect_failed)"},
		{"unknown type lists fields", map[string]any{"type": "journal_repaired", "dropped_bytes": 12.0}, "journal_repaired dropped_bytes=12"},
	}
	for _, tt := range tests {
		tt.event["time"] = stamp.Format(time.RFC3339Nano)
		got := FormatEvent(tt.event)
		if want := clock + " " + tt.want; got != want {
			t.Errorf("%s: %q, want %q", tt.name, got, want)
		}
	}
}

func TestWarningsForACommitWithoutAuthor(t *testing.T) {
	sheet := &runsheet.Sheet{Steps: []runsheet.Step{{ID: "save", Kind: runsheet.KindCommit}}}
	cfg := &config.Config{Git: config.Git{Author: "harness <harness@localhost>", DefaultAuthor: true}}
	warnings := Warnings(cfg, sheet)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "default author harness <harness@localhost>") {
		t.Errorf("warnings = %q", warnings)
	}
	cfg.Git.DefaultAuthor = false
	if warnings := Warnings(cfg, sheet); len(warnings) != 0 {
		t.Errorf("warnings with an author = %q", warnings)
	}
	sheet.Steps[0].Kind = runsheet.KindCommand
	cfg.Git.DefaultAuthor = true
	if warnings := Warnings(cfg, sheet); len(warnings) != 0 {
		t.Errorf("warnings without a commit step = %q", warnings)
	}
}

func TestFindConfigOrder(t *testing.T) {
	dir := t.TempDir()
	sheetDir := filepath.Join(dir, "sheets")
	workspace := filepath.Join(dir, "ws")
	for _, folder := range []string{sheetDir, workspace} {
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := Env{Workspace: workspace}
	sheet := filepath.Join(sheetDir, "s.yaml")

	if _, err := env.findConfig("", sheet); err == nil || !strings.Contains(err.Error(), "no harness.toml found") {
		t.Errorf("no config anywhere: %v", err)
	}
	workspaceConfig := filepath.Join(workspace, config.FileName)
	sheetConfig := filepath.Join(sheetDir, config.FileName)
	for _, path := range []string{workspaceConfig, sheetConfig} {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := env.findConfig("", sheet); got != sheetConfig {
		t.Errorf("config = %q, want the one next to the sheet", got)
	}
	if got, _ := env.findConfig("explicit.toml", sheet); got != "explicit.toml" {
		t.Errorf("config = %q, want the explicit one", got)
	}
	if got, _ := env.findConfig("", ""); got != workspaceConfig {
		t.Errorf("config = %q, want the one in --workspace", got)
	}
}

func TestEventPrinterPrintsOnlyCompleteNewLines(t *testing.T) {
	root := t.TempDir()
	run, err := rundir.Create(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printer := newEventPrinter(run, &out, false)
	if err := printer.print(); err != nil || out.Len() != 0 {
		t.Fatalf("before any event: %v %q", err, out.String())
	}
	event := func(kind string) rundir.Event { return rundir.Event{Time: time.Now(), Type: kind} }
	if err := run.AppendEvent(event(rundir.EventRunStart)); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(run.Path("events.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(`{"type":"run_end","status":"done"`); err != nil { // torn: no newline yet
		t.Fatal(err)
	}
	if err := printer.print(); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(out.String(), "\n"); lines != 1 || printer.ended {
		t.Fatalf("after one complete line: %d lines, ended %v\n%s", lines, printer.ended, out.String())
	}
	if _, err := file.WriteString("}\n"); err != nil {
		t.Fatal(err)
	}
	if err := printer.print(); err != nil {
		t.Fatal(err)
	}
	if !printer.ended || !strings.Contains(out.String(), "run ended: done") {
		t.Errorf("ended %v\n%s", printer.ended, out.String())
	}
}

func TestWaitNoticeNamesTheJobAndItsAge(t *testing.T) {
	run, err := rundir.Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if notice := waitNotice(run, time.Now()); notice != "" {
		t.Errorf("notice without state: %q", notice)
	}
	started := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	state := &rundir.State{RunID: run.ID, Job: &rundir.JobState{StepID: "full-run"}}
	state.Job.PID = 4242
	state.Job.StartedAt = started
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
	notice := waitNotice(run, started.Add(2*time.Minute+10*time.Second))
	for _, fragment := range []string{"[full-run]", "pid 4242", "running for 2m10s"} {
		if !strings.Contains(notice, fragment) {
			t.Errorf("notice lacks %q: %s", fragment, notice)
		}
	}
}
