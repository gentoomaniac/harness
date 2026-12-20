package cli

import (
	"path/filepath"
	"testing"

	"github.com/gentoomaniac/harness/pkg/rundir"
)

// A follow-up whose process died before it wrote its state is launched again for the same run
// folder: every launch gets a log of its own, none is refused because the last one exists.
func TestEachLaunchOfARunGetsItsOwnLog(t *testing.T) {
	root := t.TempDir()
	run, err := rundir.Create(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"harness-1.log", "harness-2.log", "harness-3.log"} {
		log, err := createDetachLog(run)
		if err != nil {
			t.Fatalf("launch %s: %v", want, err)
		}
		log.Close()
		if got := filepath.Base(log.Name()); got != want {
			t.Errorf("log = %s, want %s", got, want)
		}
	}
}
