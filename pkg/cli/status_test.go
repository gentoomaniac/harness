package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

var fixtureStart = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

// waitingRun is a run on step 2 of 3 that waits for a job.
func waitingRun(t *testing.T) *rundir.Run {
	t.Helper()
	run, err := rundir.CreateAt(t.TempDir(), nil, fixtureStart)
	if err != nil {
		t.Fatal(err)
	}
	events := []rundir.Event{
		{Time: fixtureStart, Type: rundir.EventRunStart, Fields: map[string]any{"steps": 3, "sheet": "/p/sheet.yaml"}},
		{Time: fixtureStart, Type: rundir.EventStepStart, Step: "build", Attempt: 1, Fields: map[string]any{"kind": "command"}},
		{Time: fixtureStart, Type: rundir.EventStepStart, Step: "full-run", Attempt: 1, Fields: map[string]any{"kind": "long_command"}},
		{Time: fixtureStart, Type: rundir.EventJobStatus, Step: "full-run", Attempt: 1, Fields: map[string]any{"last_line": "STATUS 3/11"}},
		{Time: fixtureStart, Type: rundir.EventJobStatus, Step: "full-run", Attempt: 1, Fields: map[string]any{"unreliable": "x"}},
	}
	for _, event := range events {
		if err := run.AppendEvent(event); err != nil {
			t.Fatal(err)
		}
	}
	state := &rundir.State{
		RunID: run.ID, SheetPath: "/p/sheet.yaml", Status: rundir.StatusWaitingJob, Step: 1, StepID: "full-run",
		Counters:  map[string]rundir.StepCounters{"build": {Attempts: 1}, "full-run": {Attempts: 2, Retries: 1, TriageCalls: 1}},
		StartedAt: fixtureStart,
		Job:       &rundir.JobState{StepID: "full-run", Attempt: 2, Phase: rundir.JobRunning},
	}
	state.Job.PID = 1 << 22 // no such process
	state.Job.StartedAt = fixtureStart.Add(time.Minute)
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestBuildStatusOfAWaitingRun(t *testing.T) {
	run := waitingRun(t)
	view, err := BuildStatus(run, fixtureStart.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != "waiting_job" || view.Driven {
		t.Errorf("status %q driven %v", view.Status, view.Driven)
	}
	wantStep := StepView{Index: 2, Total: 3, ID: "full-run", Kind: "long_command", Attempt: 2}
	if view.Step == nil || *view.Step != wantStep {
		t.Errorf("step = %+v, want %+v", view.Step, wantStep)
	}
	if view.Job == nil || view.Job.Alive || view.Job.ElapsedSeconds != 240 || view.Job.LastStatus != "STATUS 3/11" {
		t.Errorf("job = %+v", view.Job)
	}
	if want := (CounterView{Attempts: 3, Retries: 1, TriageCalls: 1}); view.Counters != want {
		t.Errorf("counters = %+v, want %+v", view.Counters, want)
	}
	if view.ElapsedSeconds != 300 {
		t.Errorf("elapsed = %v", view.ElapsedSeconds)
	}
}

// The number of steps comes from the state, so a status built from the tail of a long journal,
// which no longer holds run_start, still shows 2/7.
func TestBuildStatusTakesTheStepTotalFromTheState(t *testing.T) {
	run := waitingRun(t)
	state, err := run.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	state.Steps = 7
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
	view, err := BuildStatusFrom(run, fixtureStart.Add(time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if view.Step == nil || view.Step.Total != 7 {
		t.Errorf("step = %+v, want a total of 7", view.Step)
	}
}

func TestRenderStatusShowsTheOneScreen(t *testing.T) {
	run := waitingRun(t)
	view, err := BuildStatus(run, fixtureStart.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	RenderStatus(&out, view)
	for _, fragment := range []string{
		"run       " + run.ID, "sheet     /p/sheet.yaml",
		"status    waiting_job (no harness process drives it; continue with: harness resume " + run.ID + ")",
		"step      2/3  full-run  long_command  attempt 2",
		"job       pid 4194304 not running, started 4m0s ago, phase running",
		"status:   STATUS 3/11",
		"counters  attempts 3, retries 1, triage calls 1, judge round 0",
		"running for 5m0s",
	} {
		if !strings.Contains(out.String(), fragment) {
			t.Errorf("screen lacks %q:\n%s", fragment, out.String())
		}
	}
}

func TestBuildStatusOfAStoppedRunNamesTheIncident(t *testing.T) {
	run := waitingRun(t)
	state, err := run.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	ended := fixtureStart.Add(time.Hour)
	state.Status, state.Job, state.EndedAt = rundir.StatusStopped, nil, &ended
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
	incident, err := run.NewIncidentPath("full-run")
	if err != nil {
		t.Fatal(err)
	}
	if err := rundir.WriteFileAtomically(incident, []byte("# Incident\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run.AppendEvent(rundir.Event{Time: ended, Type: rundir.EventRunEnd, Fields: map[string]any{"status": "stopped", "reason": "timeout", "incident": incident}}); err != nil {
		t.Fatal(err)
	}
	view, err := BuildStatus(run, ended.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if view.Job != nil || view.ElapsedSeconds != 3600 || view.LastIncident == nil || *view.LastIncident != (IncidentView{Path: incident, Reason: "timeout"}) {
		t.Errorf("view = %+v, incident %+v", view, view.LastIncident)
	}
	var out bytes.Buffer
	RenderStatus(&out, view)
	if strings.Contains(out.String(), "no harness process") || !strings.Contains(out.String(), "took 1h0m0s") || !strings.Contains(out.String(), "timeout") {
		t.Errorf("screen:\n%s", out.String())
	}
}

func TestStatusOfARunThatWaitsForAVerdictSaysWhereAndWhatNext(t *testing.T) {
	run := waitingRun(t)
	state, err := run.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	dir := run.Path("judge", "round-2")
	state.Status, state.Job, state.JudgeRound = rundir.StatusEscalated, nil, 2
	state.JudgeWait = &rundir.JudgeWait{StepID: "full-run", Round: 2, Dir: dir, VerdictDir: dir}
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
	view, err := BuildStatus(run, fixtureStart.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if view.JudgeWait == nil || *view.JudgeWait != (JudgeWaitView{Round: 2, Folder: dir}) {
		t.Fatalf("judge wait = %+v", view.JudgeWait)
	}
	var out bytes.Buffer
	RenderStatus(&out, view)
	want := "judge     round 2: waiting for a verdict in " + dir + "; then harness resume " + run.ID
	if !strings.Contains(out.String(), want) {
		t.Errorf("screen lacks %q:\n%s", want, out.String())
	}
}

func TestBuildStatusOfARunWithoutStateIsStarting(t *testing.T) {
	run, err := rundir.Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := BuildStatus(run, time.Now())
	if err != nil || view.Status != "starting" {
		t.Errorf("view %+v, err %v", view, err)
	}
}

func TestStatusJSONFieldNamesAreStable(t *testing.T) {
	run := waitingRun(t)
	view, err := BuildStatus(run, fixtureStart.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(content, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"run_id", "folder", "sheet", "status", "driven", "started_at", "elapsed_seconds", "step", "job", "counters"} {
		if _, ok := fields[name]; !ok {
			t.Errorf("JSON lacks %q: %s", name, content)
		}
	}
	step := fields["step"].(map[string]any)
	for _, name := range []string{"index", "total", "id", "kind", "attempt"} {
		if _, ok := step[name]; !ok {
			t.Errorf("step JSON lacks %q", name)
		}
	}
}
