package engine

import (
	"strings"
	"testing"
)

func TestEveryEndOfARunWritesReportMd(t *testing.T) {
	tests := []struct {
		name, onFail string
		want         []string
	}{
		{"done", "", []string{"- result: `done`", "failures caught: none"}},
		{"escalated", "escalate", []string{"- result: `escalated` (`expect_failed`)", "| `expect_failed` | `F3` | 1 | 0 | 0 | 1 | 1 |"}},
		{"stopped", "stop", []string{"- result: `stopped` (`expect_failed`)", "| `expect_failed` | `F3` | 1 | 0 | 0 | 0 | 1 |"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command, onFail := `echo ok`, ""
			if tt.onFail != "" {
				command, onFail = `echo nope`, "\n    on_fail: "+tt.onFail
			}
			ws := newWorkspace(t)
			engine, run := ws.engine(`
name: reported
report:
  failure_names: {expect_failed: F3}
steps:
  - id: only
    kind: command
    command: ` + command + `
    expect: {contains: ok}` + onFail + `
`)
			mustRun(t, engine)
			report := readFile(t, run.Path("report.md"))
			for _, want := range append(tt.want, "- unattended: yes") {
				if !strings.Contains(report, want) {
					t.Errorf("report.md lacks %q:\n%s", want, report)
				}
			}
		})
	}
}
