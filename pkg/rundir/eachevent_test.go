package rundir

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestEachEventSkipsDamagedLinesAndTheTornEnd(t *testing.T) {
	run, err := Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if skipped, err := run.EachEvent(context.Background(), func(map[string]any) { t.Error("event without a journal") }); skipped != 0 || err != nil {
		t.Fatalf("no journal: skipped %d, err %v", skipped, err)
	}
	journal := `{"type":"a"}` + "\n" + "not json\n" + `{"type":"` + strings.Repeat("x", 3*maxEventLineBytes) + `"}` + "\n" + `{"type":"b"}` + "\n" + `{"type":"torn`
	if err := os.WriteFile(run.Path("events.jsonl"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	var types []string
	skipped, err := run.EachEvent(context.Background(), func(event map[string]any) { types = append(types, event["type"].(string)) })
	if err != nil || skipped != 3 || strings.Join(types, ",") != "a,b" {
		t.Errorf("types %v, skipped %d, err %v; want a,b and 3 skipped (the torn end counts)", types, skipped, err)
	}
}

func TestEachEventStopsWhenTheContextEnds(t *testing.T) {
	run, err := Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(run.Path("events.jsonl"), []byte(strings.Repeat(`{"type":"a"}`+"\n", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := run.EachEvent(ctx, func(map[string]any) {}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestJournalAndStateAreReadOnlyAsBoundedRegularFiles(t *testing.T) {
	run, err := Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte(`{"type":"a"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"events.jsonl", "state.json"} {
		if err := os.Symlink(outside, run.Path(name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := run.EachEvent(context.Background(), func(map[string]any) {}); err == nil {
		t.Error("a symlinked journal was read")
	}
	if _, err := run.LoadState(); err == nil {
		t.Error("a symlinked state.json was read")
	}
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegularFile(fifo, 10); err == nil {
		t.Error("a FIFO was read")
	}
	if _, err := ReadRegularFile(outside, 5); err == nil {
		t.Error("a file over the limit was read")
	}
}
