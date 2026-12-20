package rundir

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCreateMakesFoldersAndSuffixesTakenIds(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 19, 10, 30, 0, 0, time.UTC)
	var ids []string
	for range 3 {
		run, err := CreateAt(root, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, run.ID)
		for _, sub := range subdirs {
			if info, err := os.Stat(run.Path(sub)); err != nil || !info.IsDir() {
				t.Errorf("%s missing in run %s", sub, run.ID)
			}
		}
	}
	want := []string{"20261219-103000", "20261219-103000-2", "20261219-103000-3"}
	for i := range want {
		if ids[i] != want[i] {
			t.Errorf("ids = %v, want %v", ids, want)
		}
	}
}

func TestNextModelPathCountsTheCallsOfOneStep(t *testing.T) {
	run, err := Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"build-1.json", "build-2.json", "build-fix-x-1-7.json", "build-3.log", "other-9.json"} {
		if err := os.WriteFile(run.Path("model", name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for step, want := range map[string]string{"build": "build-3.json", "build-fix-x-1": "build-fix-x-1-8.json", "new": "new-1.json"} {
		got, err := run.NextModelPath(step)
		if err != nil || got != run.Path("model", want) {
			t.Errorf("NextModelPath(%q) = %q, %v, want %s", step, got, err, want)
		}
	}
}

func TestListLatestAndOpen(t *testing.T) {
	root := t.TempDir()
	if ids, err := List(root); err != nil || len(ids) != 0 {
		t.Fatalf("List on empty workspace = %v, %v", ids, err)
	}
	if _, err := Latest(root, nil); err == nil {
		t.Error("Latest without runs: want an error")
	}
	now := time.Date(2026, 12, 19, 10, 30, 0, 0, time.UTC)
	for range 10 {
		if _, err := CreateAt(root, nil, now); err != nil {
			t.Fatal(err)
		}
	}
	later, err := CreateAt(root, nil, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ids, _ := List(root)
	if ids[1] != "20261219-103000-2" || ids[9] != "20261219-103000-10" {
		t.Errorf("ids sorted wrongly: %v", ids)
	}
	latest, err := Latest(root, nil)
	if err != nil || latest.ID != later.ID {
		t.Errorf("Latest = %v, %v; want %s", latest, err, later.ID)
	}
	if _, err := Open(root, nil, "../x"); err == nil {
		t.Error("Open with a path: want an error")
	}
	if _, err := Open(root, nil, "nope"); err == nil {
		t.Error("Open of a missing run: want an error")
	}
}

func TestStateRoundTripAndMissing(t *testing.T) {
	run, _ := Create(t.TempDir(), nil)
	if run.HasState() {
		t.Error("new run has state")
	}
	state := &State{RunID: run.ID, Status: StatusWaitingJob, Counters: map[string]StepCounters{"a": {Attempts: 2}}}
	state.Job = &JobState{StepID: "a", Attempt: 2, ExitPath: "/x"}
	state.Job.PID = 42
	if err := run.SaveState(state); err != nil {
		t.Fatal(err)
	}
	got, err := run.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusWaitingJob || got.Counters["a"].Attempts != 2 || got.Job.PID != 42 || got.Job.ExitPath != "/x" {
		t.Errorf("state = %+v", got)
	}
	entries, _ := os.ReadDir(run.Dir)
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp") {
			t.Errorf("temp file left: %s", entry.Name())
		}
	}
}

func TestReadEventsTailKeepsOnlyWholeLinesOfTheEnd(t *testing.T) {
	run, _ := Create(t.TempDir(), nil)
	for i := 0; i < 200; i++ {
		event := Event{Time: time.Now(), Type: EventWarning, Fields: map[string]any{"message": fmt.Sprintf("event %03d", i)}}
		if err := run.AppendEvent(event); err != nil {
			t.Fatal(err)
		}
	}
	events, err := run.ReadEventsTail(1000)
	if err != nil || len(events) < 3 || len(events) > 20 {
		t.Fatalf("got %d events, %v", len(events), err)
	}
	if last := events[len(events)-1]["message"]; last != "event 199" {
		t.Errorf("last event = %v", last)
	}
	all, err := run.ReadEventsTail(1 << 20)
	if err != nil || len(all) != 200 {
		t.Errorf("a tail longer than the journal gave %d events, %v", len(all), err)
	}
}

func TestEventsAreOneObjectPerLine(t *testing.T) {
	run, _ := Create(t.TempDir(), nil)
	err := run.AppendEvent(Event{Time: time.Now(), Type: EventCommandEnd, Step: "s", Attempt: 1, Fields: map[string]any{"exit": 3}})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.AppendEvent(Event{Time: time.Now(), Type: EventRunEnd}); err != nil {
		t.Fatal(err)
	}
	events, err := run.ReadEvents()
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %v, %v", events, err)
	}
	first := events[0]
	if first["type"] != "command_end" || first["step"] != "s" || first["attempt"] != float64(1) || first["exit"] != float64(3) {
		t.Errorf("first event = %v", first)
	}
}

func TestLockIsExclusive(t *testing.T) {
	root := t.TempDir()
	first, _ := Create(root, nil)
	second, _ := Open(root, nil, first.ID)
	if err := first.Lock(); err != nil {
		t.Fatal(err)
	}
	err := second.Lock()
	if err == nil || !strings.Contains(err.Error(), "is locked by another harness process") {
		t.Fatalf("second Lock error = %v", err)
	}
	first.Unlock()
	if err := second.Lock(); err != nil {
		t.Errorf("Lock after Unlock: %v", err)
	}
	second.Unlock()
}

func TestNewIncidentPathCounts(t *testing.T) {
	run, _ := Create(t.TempDir(), nil)
	path, _ := run.NewIncidentPath("build")
	if filepath.Base(path) != "01-build.md" {
		t.Errorf("first = %s", path)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	path, _ = run.NewIncidentPath("test")
	if filepath.Base(path) != "02-test.md" {
		t.Errorf("second = %s", path)
	}
}

func TestLockedSeesAnotherHandleHoldingTheLock(t *testing.T) {
	root := t.TempDir()
	run, err := Create(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if run.Locked() {
		t.Error("a run nobody locked reports Locked")
	}
	if _, err := os.Stat(run.Path(lockFile)); !os.IsNotExist(err) {
		t.Errorf("Locked created the lock file: %v", err)
	}
	other, err := Open(root, nil, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Lock(); err != nil {
		t.Fatal(err)
	}
	if !run.Locked() {
		t.Error("Locked does not see the lock of another handle")
	}
	other.Unlock()
	if run.Locked() {
		t.Error("Locked still true after Unlock")
	}
	if err := run.Lock(); err != nil {
		t.Errorf("Lock after a probe: %v", err)
	}
}
