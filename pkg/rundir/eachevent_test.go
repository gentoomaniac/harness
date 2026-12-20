package rundir

import (
	"os"
	"strings"
	"testing"
)

func TestEachEventSkipsDamagedLinesAndTheTornEnd(t *testing.T) {
	run, err := Create(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if skipped, err := run.EachEvent(func(map[string]any) { t.Error("event without a journal") }); skipped != 0 || err != nil {
		t.Fatalf("no journal: skipped %d, err %v", skipped, err)
	}
	journal := `{"type":"a"}` + "\n" + "not json\n" + `{"type":"` + strings.Repeat("x", 3*maxEventLineBytes) + `"}` + "\n" + `{"type":"b"}` + "\n" + `{"type":"torn`
	if err := os.WriteFile(run.Path("events.jsonl"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	var types []string
	skipped, err := run.EachEvent(func(event map[string]any) { types = append(types, event["type"].(string)) })
	if err != nil || skipped != 2 || strings.Join(types, ",") != "a,b" {
		t.Errorf("types %v, skipped %d, err %v; want a,b and 2 skipped", types, skipped, err)
	}
}
