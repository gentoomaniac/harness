package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// flakyProject copies examples/flaky-project (the fake project modelled on the failures F1-F6 of
// docs/requirements.md) to a temp folder. withRepository makes it a repository, which the fix
// list needs to commit.
func flakyProject(t *testing.T, withRepository bool) *project {
	t.Helper()
	work := t.TempDir()
	if out, err := exec.Command("cp", "-a", "../../examples/flaky-project/.", work).CombinedOutput(); err != nil {
		t.Fatalf("copy the example: %v\n%s", err, out)
	}
	reset := exec.Command("./reset.sh")
	reset.Dir = work
	if out, err := reset.CombinedOutput(); err != nil {
		t.Fatalf("reset the example: %v\n%s", err, out)
	}
	if withRepository {
		for _, args := range [][]string{
			{"init", "-q"}, {"add", "."}, {"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "baseline"},
		} {
			cmd := exec.Command("git", args...)
			cmd.Dir = work
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	return &project{t: t, dir: work}
}

// reportOf is the report.md of the run whose output is stdout.
func (p *project) reportOf(stdout string) string {
	p.t.Helper()
	return p.read(filepath.Join("harness", "runs", runID(p.t, stdout), "report.md"))
}

// TestFlakyProjectRunFinishesAfterTheHarnessCaughtThreeFailures: a stale "done" status from an
// earlier run, a check that says FAIL under a long packet, and a model that stops early and
// looks in the wrong folder. The run ends done only because every step's own check passed.
func TestFlakyProjectRunFinishesAfterTheHarnessCaughtThreeFailures(t *testing.T) {
	p := flakyProject(t, false)
	stdout, stderr, code := p.harness("run", "sheet.yaml")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "stdout", stdout, "result: done, exit code 0", "report ")
	if id := strings.TrimSpace(p.read("job.id")); id == "earlier-run" || !strings.HasPrefix(id, "run-") {
		t.Errorf("job.id = %q: the job did not run, or its status was taken from the earlier run", id)
	}
	if got := p.read("check.state"); got != "PASS\n" {
		t.Errorf("check.state = %q", got)
	}

	wantContains(t, "report.md", p.reportOf(stdout),
		"- result: `done`", "- unattended: yes",
		"| `build` | `long_command` | `ok` | 1 | 0 | 0 | 0 |",
		"| `check` | `command` | `ok` | 2 | 1 | 1 | 0 | 900/60 |",
		"| `retitle` | `edit_from_words` | `ok` | 1 | 0 | 0 | 1 | 3980/107 |",
		"| `expect_failed` | `F3` | 1 | 1 | 1 | 0 | 0 |",
		"- model calls: 2 (6 requests, 1 nudges, 0 MCP tool calls)",
		"- tokens: 4880 in, 167 out",
		"failures caught: `F3 expect_failed` x1",
	)
}

// TestFlakyProjectStaleStatusIsNotSuccess is F1: the job dies, the status still says done.
func TestFlakyProjectStaleStatusIsNotSuccess(t *testing.T) {
	p := flakyProject(t, false)
	stdout, stderr, code := p.harness("run", "stale-status.yaml", "--config", "no-triage.toml")
	if code != 3 {
		t.Fatalf("exit %d, want 3 (escalated)\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "report.md", p.reportOf(stdout),
		"- result: `escalated` (`stale_or_not_fresh`)", "| `stale_or_not_fresh` | `F1` | 1 | 0 | 0 | 1 | 1 |", "| `build` | `long_command` | `failed (stale_or_not_fresh)` |")
}

// TestFlakyProjectFailedCheckUnderAClaimOfDoneEscalates is F3 and F4: the packet announces that
// everything is done, 400 lines later its last line says FAIL. The incident is capped.
func TestFlakyProjectFailedCheckUnderAClaimOfDoneEscalates(t *testing.T) {
	p := flakyProject(t, false)
	stdout, stderr, code := p.harness("run", "false-done.yaml", "--config", "no-triage.toml")
	if code != 3 {
		t.Fatalf("exit %d, want 3 (escalated)\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "report.md", p.reportOf(stdout), "- result: `escalated` (`expect_failed`)", "| `expect_failed` | `F3` | 1 | 0 | 0 | 1 | 1 |")
	incidents, _ := filepath.Glob(filepath.Join(p.dir, "harness", "runs", "*", "incidents", "*.md"))
	if len(incidents) != 1 {
		t.Fatalf("incidents = %v", incidents)
	}
	incident, err := os.ReadFile(incidents[0])
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(incident), "\n"); lines > 150 || !strings.Contains(string(incident), "make check: FAIL") {
		t.Errorf("incident has %d lines, want a capped output that still ends in the FAIL line:\n%s", lines, incident)
	}
}

// TestFlakyProjectModelThatStopsEarlyNeverPassesAStep is F4 on the model side: three prose
// answers and no finish_step. The step stays failed and the run escalates.
func TestFlakyProjectModelThatStopsEarlyNeverPassesAStep(t *testing.T) {
	p := flakyProject(t, false)
	stdout, stderr, code := p.harness("run", "early-stop.yaml", "--config", "early-stop.toml")
	if code != 3 {
		t.Fatalf("exit %d, want 3 (escalated)\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "report.md", p.reportOf(stdout), "- result: `escalated`", "| `check` | `command` | `failed (expect_failed)` | 1 | 0 | 1 | 2 |", "- model calls: 1 (3 requests, 2 nudges")
	if got := p.read("check.state"); got != "FAIL\n" {
		t.Errorf("check.state = %q: the harness changed something it was not told to", got)
	}
}

// TestFlakyProjectJobOutlivesTheHarness is F5: the harness is interrupted while the job works;
// the resume waits for it and the report says that somebody had to resume.
func TestFlakyProjectJobOutlivesTheHarness(t *testing.T) {
	p := flakyProject(t, false)
	run := p.start("run", "outlives.yaml", "--config", "no-triage.toml")
	run.waitForOutput(t, "job started")
	// The job must still be working when the harness goes: its new id is written and its done
	// mark (left over from the earlier run) is gone.
	p.waitUntil("the job to be running", func() bool {
		id, err := os.ReadFile(filepath.Join(p.dir, "job.id"))
		_, doneErr := os.Stat(filepath.Join(p.dir, "job.done"))
		return err == nil && strings.TrimSpace(string(id)) != "earlier-run" && os.IsNotExist(doneErr)
	})
	run.signal(t, syscall.SIGINT)
	if code := run.wait(t); code != 4 {
		t.Fatalf("exit %d, want 4 (interrupted)\n%s", code, run.stdout.String())
	}
	id := runID(t, run.stdout.String())
	p.waitForFile("job.done")

	stdout, stderr, code := p.harness("resume", id, "--config", "no-triage.toml")
	if code != 0 {
		t.Fatalf("resume exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "report.md", p.read(filepath.Join("harness", "runs", id, "report.md")), "- result: `done`", "- unattended: no")
}

// TestFlakyProjectFixListIsAppliedAndCounted: the judge asks for one fix, the harness applies and
// commits it, the second round approves.
func TestFlakyProjectFixListIsAppliedAndCounted(t *testing.T) {
	p := flakyProject(t, true)
	stdout, stderr, code := p.harness("run", "fix-list.yaml", "--config", "no-triage.toml")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "report.md", p.reportOf(stdout),
		"- result: `done`", "- judge rounds: 2", "round 1: `CHANGES REQUIRED`, fix list", "round 2: `APPROVED`", "- fix rounds applied: 1 (1 edits)")
	if got := p.read("page.txt"); got != "Title: final\nA short page.\n" {
		t.Errorf("page.txt = %q", got)
	}
}
