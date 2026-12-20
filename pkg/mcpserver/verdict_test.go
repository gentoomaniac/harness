package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	packetScript = "#!/bin/sh\nmkdir -p out/packet\necho 'build: PASS' > out/summary.txt\necho 'OK packet ready missing=[]'\n"
	judgeSheet   = `name: judge
steps:
  - id: judge
    kind: judge
    packet:
      command: ./packet.sh
      expect: {last_line: '^OK .* missing=\[\]$'}
    packet_path: out/packet
    checks:
      - path: out/summary.txt
        contains: '^build: PASS$'
  - id: after
    kind: command
    command: echo after
`
	validFixes = `{"steps": [{"id": "title", "kind": "edit", "file": "page.txt", "old": "draft", "new": "final"}]}`
)

// judgeWorkspace is a workspace whose sheet judge.yaml waits for a verdict (judge mode stop).
func judgeWorkspace(t *testing.T) *workspace {
	t.Helper()
	w := newWorkspace(t)
	w.write("harness.toml", "[workspace]\nroot = \".\"\n[commands]\nallow = [[\"./packet.sh\"], [\"echo\", \"*\"]]\n[limits]\ntriage = 0\nfix_bytes = 2048\n[mcp]\nsheets = [\"*.yaml\"]\n")
	w.write("packet.sh", packetScript)
	if err := os.Chmod(filepath.Join(w.root, "packet.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.write("judge.yaml", judgeSheet)
	return w
}

func TestSubmitVerdictApprovesAWaitingRunAndResumesIt(t *testing.T) {
	w := judgeWorkspace(t)
	session := w.connect()
	started, errText := call(t, session, "run", map[string]any{"sheet": "judge.yaml"})
	if errText != "" {
		t.Fatal(errText)
	}
	id := started["run_id"].(string)
	status := waitForStatus(t, session, id, "escalated")
	if status["judge_wait"] == nil {
		t.Fatalf("the run does not wait for a verdict: %v", status)
	}

	answer, errText := call(t, session, "submit_verdict", map[string]any{"run_id": id, "round": 1, "verdict": "APPROVED", "reasons": "looks fine\x1b[2J"})
	if errText != "" {
		t.Fatal(errText)
	}
	verdictDir, _ := answer["verdict_dir"].(string)
	if !strings.HasPrefix(verdictDir, w.root) {
		t.Errorf("verdict_dir = %q", verdictDir)
	}
	waitForStatus(t, session, id, "done")

	written, err := os.ReadFile(filepath.Join(verdictDir, "verdict.md"))
	if err != nil || !strings.HasPrefix(string(written), "APPROVED\n") || strings.ContainsRune(string(written), 0x1b) {
		t.Errorf("verdict.md = %q, %v", written, err)
	}
	if _, errText := call(t, session, "submit_verdict", map[string]any{"run_id": id, "round": 1, "verdict": "APPROVED"}); !strings.Contains(errText, "does not wait") {
		t.Errorf("a verdict for a finished run: %q", errText)
	}
}

func TestSubmitVerdictWithFixesIsHandedToTheRun(t *testing.T) {
	w := judgeWorkspace(t)
	session := w.connect()
	started, _ := call(t, session, "run", map[string]any{"sheet": "judge.yaml"})
	id := started["run_id"].(string)
	waitForStatus(t, session, id, "escalated")

	if _, errText := call(t, session, "submit_verdict", map[string]any{"run_id": id, "round": 1, "verdict": "CHANGES REQUIRED", "fixes": validFixes}); errText != "" {
		t.Fatal(errText)
	}

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		events, _ := os.ReadFile(filepath.Join(w.root, "harness", "runs", id, "events.jsonl"))
		if strings.Contains(string(events), `"verdict":"CHANGES REQUIRED"`) && strings.Contains(string(events), `/judge/round-1/fixes.json"`) {
			written, err := os.ReadFile(filepath.Join(w.root, "harness", "runs", id, "judge", "round-1", "fixes.json"))
			if err != nil || string(written) != validFixes {
				t.Errorf("fixes.json = %q, %v", written, err)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	events, _ := os.ReadFile(filepath.Join(w.root, "harness", "runs", id, "events.jsonl"))
	t.Fatalf("the run did not read the verdict and its fix list; events:\n%s", events)
}

func TestSubmitVerdictRefusesBadInput(t *testing.T) {
	w := judgeWorkspace(t)
	session := w.connect()
	started, _ := call(t, session, "run", map[string]any{"sheet": "judge.yaml"})
	id := started["run_id"].(string)
	waitForStatus(t, session, id, "escalated")
	hello, _ := call(t, session, "run", map[string]any{"sheet": "hello.yaml"})
	helloID := hello["run_id"].(string)
	waitForStatus(t, session, helloID, "done")

	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"a verdict for another round", map[string]any{"run_id": id, "round": 2, "verdict": "APPROVED"}, "waits for the verdict of judge round 1, not round 2"},
		{"a verdict without a round number", map[string]any{"run_id": id, "round": 0, "verdict": "APPROVED"}, "round: required"},
		{"a verdict that is no verdict", map[string]any{"run_id": id, "round": 1, "verdict": "approved"}, "exactly"},
		{"no verdict", map[string]any{"run_id": id}, "verdict"},
		{"no run", map[string]any{"round": 1, "verdict": "APPROVED"}, "run_id"},
		{"a run id that climbs", map[string]any{"run_id": "../..", "round": 1, "verdict": "APPROVED"}, "invalid run id"},
		{"a run that does not wait", map[string]any{"run_id": helloID, "round": 1, "verdict": "APPROVED"}, "does not wait"},
		{"fixes with an approval", map[string]any{"run_id": id, "round": 1, "verdict": "APPROVED", "fixes": validFixes}, "approved verdict takes no fix list"},
		{"fixes that are no JSON", map[string]any{"run_id": id, "round": 1, "verdict": "CHANGES REQUIRED", "fixes": "not json"}, "fix list"},
		{"fixes of the wrong shape", map[string]any{"run_id": id, "round": 1, "verdict": "CHANGES REQUIRED", "fixes": `{"steps": [{"id": "x", "kind": "command", "command": "rm -rf /"}]}`}, "fix list"},
		{"oversized fixes", map[string]any{"run_id": id, "round": 1, "verdict": "CHANGES REQUIRED", "fixes": strings.Repeat(" ", 2049)}, "fix_bytes"},
		{"oversized reasons", map[string]any{"run_id": id, "round": 1, "verdict": "CHANGES REQUIRED", "reasons": strings.Repeat("x", maxReasonBytes+1)}, "reasons"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if answer, errText := call(t, session, "submit_verdict", tt.args); errText == "" || !strings.Contains(errText, tt.want) {
				t.Errorf("answer %v, error %q; want an error mentioning %q", answer, errText, tt.want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(w.root, "harness", "runs", id, "judge", "round-1", "verdict.md")); err == nil {
		t.Error("a refused verdict was written")
	}
}
