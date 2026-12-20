package report

import (
	"context"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

func TestKnownFixStepsAreRowsButNotStepsOfTheSheet(t *testing.T) {
	run := journalRun(t, rundir.State{Status: rundir.StatusDone, Steps: 1}, `
0s step_start check "kind":"command"
1s step_end check "ok":false,"reason":"expect_failed"
1s step_start check-fix-repair-1 "kind":"edit","fix_of":"check"
1s step_end check-fix-repair-1 "ok":true
2s step_start check "kind":"command"
2s step_end check "ok":true
`)
	rep, err := Build(context.Background(), run, nil, start)
	if err != nil {
		t.Fatal(err)
	}
	markdown := rep.Markdown()
	for _, want := range []string{"## Steps (1 of 1 reached)", "| `check-fix-repair-1` | `edit, fix of check` | `ok` |", "- steps: 1 of 1 passed, 3 attempts"} {
		if !strings.Contains(markdown, want) {
			t.Errorf("report lacks %q:\n%s", want, markdown)
		}
	}
}
