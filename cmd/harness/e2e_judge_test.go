package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// judgeExample copies examples/judge to a temp folder and returns it as a project.
func judgeExample(t *testing.T) *project {
	t.Helper()
	work := t.TempDir()
	if out, err := exec.Command("cp", "-a", "../../examples/judge/.", work).CombinedOutput(); err != nil {
		t.Fatalf("copy the example: %v\n%s", err, out)
	}
	// The fixes are committed, so the project is a repository.
	for _, args := range [][]string{
		{"init", "-q"}, {"add", "."}, {"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "baseline"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return &project{t: t, dir: work}
}

// TestJudgeExampleRuns runs examples/judge: the fake judge asks for a fix in round 1 and
// approves in round 2.
func TestJudgeExampleRuns(t *testing.T) {
	p := judgeExample(t)
	plan, _, code := p.harness("run", "sheet.yaml", "--dry-run")
	if code != 0 {
		t.Fatalf("dry run exit %d\n%s", code, plan)
	}
	wantContains(t, "plan", plan, "3 steps", "packet: ./packet.sh", "judge: ./judge.sh {packet} {verdict_dir}", "the last judge verdict")

	stdout, stderr, code := p.harness("run", "sheet.yaml")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "stdout", stdout, "verdict of round 1: CHANGES REQUIRED", "applied 1 edits to 1 files", "verdict of round 2: APPROVED", "result: done, exit code 0")
	if got := p.read("page.txt"); got != "Title: final\nA short page.\n" {
		t.Errorf("page.txt = %q", got)
	}
}

// TestJudgeStopWaitsForAVerdictHandedInByHand is the stop flow of design.md §5 on the example
// with judge mode stop: the run escalates, a person hands in a verdict with a fix list, and
// resume goes on.
func TestJudgeStopWaitsForAVerdictHandedInByHand(t *testing.T) {
	p := judgeExample(t)
	config := strings.Replace(p.read("harness.toml"), `mode = "call"`, `mode = "stop"`, 1)
	p.write("harness.toml", config, 0o644)

	stdout, stderr, code := p.harness("run", "sheet.yaml")
	if code != 3 {
		t.Fatalf("exit %d, want 3 (escalated)\n%s\n%s", code, stdout, stderr)
	}
	id := runID(t, stdout)
	round := filepath.Join(p.dir, "harness", "runs", id, "judge", "round-1")
	wantContains(t, "stdout", stdout, "judge round 1 (mode stop)", "result: escalated, exit code 3,", "reason awaiting_verdict",
		"waiting for a verdict in "+round, "harness verdict "+id+" pass|fail", "harness resume "+id)
	if _, err := os.Stat(filepath.Join(round, "request.md")); err != nil {
		t.Fatal(err)
	}

	status, _, _ := p.harness("status", id)
	wantContains(t, "status", status, "round 1: waiting for a verdict in "+round+"; then harness resume "+id)
	asJSON, _, _ := p.harness("status", id, "--json")
	wantContains(t, "status --json", asJSON, `"judge_wait"`, `"round": 1`)

	// A fix list that is not valid is refused when it is handed in; nothing is written.
	p.write("bad.json", `{"steps": []}`, 0o644)
	if _, stderr, code := p.harness("verdict", id, "fail", "--fixes", "bad.json"); code == 0 || !strings.Contains(stderr, "not a valid fix list") {
		t.Errorf("a bad fix list: exit %d\n%s", code, stderr)
	}
	p.write("fixes.json", `{"steps": [{"id": "title", "kind": "edit", "file": "page.txt", "old": "draft", "new": "final"}]}`, 0o644)
	stdout, stderr, code = p.harness("verdict", id, "fail", "--fixes", "fixes.json", "--reason", "title")
	if code != 0 {
		t.Fatalf("verdict exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "verdict output", stdout, "verdict written to "+round, "harness resume "+id)
	if verdict := p.read(filepath.Join("harness", "runs", id, "judge", "round-1", "verdict.md")); verdict != "CHANGES REQUIRED\n\ntitle\n" {
		t.Errorf("verdict.md = %q", verdict)
	}

	// Round 2 of the example sheet waits again, for a verdict that approves.
	stdout, stderr, code = p.harness("resume", id)
	if code != 3 {
		t.Fatalf("resume exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "resume", stdout, "verdict of round 1: CHANGES REQUIRED", "applied 1 edits", "judge round 2")
	if got := p.read("page.txt"); got != "Title: final\nA short page.\n" {
		t.Errorf("page.txt = %q", got)
	}
	if _, stderr, code := p.harness("verdict", id, "pass"); code != 0 {
		t.Fatalf("verdict pass: exit %d\n%s", code, stderr)
	}
	stdout, stderr, code = p.harness("resume", id)
	if code != 0 {
		t.Fatalf("resume exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "resume", stdout, "verdict of round 2: APPROVED", "result: done, exit code 0")
}

const e2eFourFilesJudgeSheet = `name: at7
steps:
  - id: judge
    kind: judge
    packet:
      command: ./packet.sh
      expect: {last_line: '^OK .* missing=\[\]$'}
    packet_path: out
    checks:
      - path: out/summary.txt
        contains: ['^make check: PASS$']
  - id: fixes
    kind: apply_fixes
    verify: {command: cat a.txt b.txt c.txt d.txt, expect: {not_contains: broken}}
    commit_message: Apply the judge's fixes
`

// TestAT7FixListThroughTheBinary is acceptance test 7 with the built binary: a fake judge
// command writes a fix list of four exact edits, the harness applies them, the verify command
// passes and one commit holds the four files.
func TestAT7FixListThroughTheBinary(t *testing.T) {
	p := newProject(t)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = p.dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		p.write(name, "state: broken\n", 0o644)
		git("add", name)
	}
	git("-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "four files")
	before := git("rev-parse", "HEAD")

	p.write("packet.sh", "#!/bin/sh\nmkdir -p out\necho 'make check: PASS' > out/summary.txt\necho 'OK packet missing=[]'\n", 0o755)
	p.write("judge.sh", `#!/bin/sh
printf 'CHANGES REQUIRED\n' > "$2/verdict.md"
cat > "$2/fixes.json" <<'EOF'
{"steps": [
  {"id": "a", "kind": "edit", "file": "a.txt", "old": "broken", "new": "fixed"},
  {"id": "b", "kind": "edit", "file": "b.txt", "old": "broken", "new": "fixed"},
  {"id": "c", "kind": "edit", "file": "c.txt", "old": "broken", "new": "fixed"},
  {"id": "d", "kind": "edit", "file": "d.txt", "old": "broken", "new": "fixed"}
]}
EOF
`, 0o755)
	p.write("harness.toml", `[workspace]
root = "."

[git]
author = "Test <test@example.com>"

[commands]
allow = [["./packet.sh"], ["./judge.sh", "*"], ["cat", "*"]]

[limits]
triage = 0

[judge]
mode = "call"
command = "./judge.sh {packet} {verdict_dir}"
`, 0o644)
	p.write("sheet.yaml", e2eFourFilesJudgeSheet, 0o644)

	stdout, stderr, code := p.harness("run", "sheet.yaml")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	wantContains(t, "stdout", stdout, "applied 4 edits to 4 files", "result: done, exit code 0")
	if count := git("rev-list", "--count", before+"..HEAD"); count != "1" {
		t.Errorf("%s commits, want 1", count)
	}
	if files := git("show", "--name-only", "--format=", "HEAD"); files != "a.txt\nb.txt\nc.txt\nd.txt" {
		t.Errorf("the commit holds %q", files)
	}
}
