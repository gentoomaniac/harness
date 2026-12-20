package engine

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
	"github.com/gentoomaniac/harness/pkg/sandbox"
)

// deafAfterWait is the real podman, except that once `podman wait` has returned it cannot
// inspect any container: the end of the command is then unconfirmed.
type deafAfterWait struct{ waited atomic.Bool }

func (d *deafAfterWait) Podman(ctx context.Context, args ...string) (sandbox.Output, error) {
	if d.waited.Load() && args[0] == "container" && args[1] == "inspect" {
		return sandbox.Output{ExitCode: 125, Stderr: []byte("Error: the storage is unreachable")}, nil
	}
	out, err := sandbox.ExecRunner{}.Podman(ctx, args...)
	if args[0] == "wait" {
		d.waited.Store(true)
	}
	return out, err
}

// A container whose end cannot be confirmed may still be writing: the run stops at once, with
// no retry, no triage and no fix, and the incident says which container and how to go on.
func TestSandboxStopsTheRunWhenAContainerMayStillRun(t *testing.T) {
	ws := sandboxWorkspace(t)
	ws.script(`echo ok`)
	triager := &fakeTriager{decisions: []TriageDecision{{Decision: DecisionRetry}}}
	engine, run := ws.boxed(`
name: unconfirmed
steps:
  - id: run
    kind: command
    command: ./t.sh
    on_fail: retry
    retries: 2
`, func(o *Options) {
		o.SandboxRunner = &deafAfterWait{}
		o.Triage = triager
	})

	outcome := mustRun(t, engine)
	if outcome.Status != rundir.StatusStopped || outcome.Reason != ReasonSandboxUnconfirmed {
		t.Fatalf("outcome = %+v, want stopped with %s", outcome, ReasonSandboxUnconfirmed)
	}
	state := loadState(t, run)
	if counters := state.Counters["run"]; counters.Attempts != 1 || counters.Retries != 0 || counters.TriageCalls != 0 {
		t.Errorf("counters = %+v, want one attempt, no retry, no triage", counters)
	}
	if triager.calls() != 0 {
		t.Errorf("triage was asked %d times", triager.calls())
	}
	id := state.Sandbox.Container.ID
	incident := readFile(t, outcome.Incident)
	if id == "" || !strings.Contains(incident, id[:12]) || !strings.Contains(incident, "harness resume") {
		t.Errorf("container id %q, incident:\n%s", id, incident)
	}
}
