package engine

import (
	"path/filepath"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/sandbox/sandboxtest"
)

// The command runs as its argv says even when the image declares an ENTRYPOINT, which would
// otherwise take the argv as its own arguments.
func TestSandboxRunsTheArgvWhateverTheImageEntrypointIs(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.cfg.Sandbox.Image, _ = sandboxtest.Derived(t, `ENTRYPOINT ["/bin/false"]`)
	ws.script(`echo ran > ran.txt`)
	engine, _ := ws.boxed(boxedSheet)
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := readFile(t, filepath.Join(ws.root, "ran.txt")); got != "ran\n" {
		t.Errorf("ran.txt = %q", got)
	}
}
