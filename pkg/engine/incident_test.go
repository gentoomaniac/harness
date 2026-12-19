package engine

import (
	"os"
	"strings"
	"testing"
)

// An incident file is read in a terminal: nothing a command printed or a model wrote may act there.
func TestIncidentEscapesWhatCommandsAndModelsWrite(t *testing.T) {
	ws := newWorkspace(t)
	ws.write("evil.txt", "clear\x1b[2J\rovertype\u202e\n")
	triager := &fakeTriager{decisions: []TriageDecision{{Decision: DecisionEscalate, Notes: "line one\nline\x1b[1mtwo"}}}
	engine, _ := ws.engine(`
name: evil
steps:
  - id: evil
    kind: command
    command: cat evil.txt
    expect: {contains: 'never there'}
    on_fail: escalate
`, func(o *Options) { o.Triage = triager })
	outcome := mustRun(t, engine)

	incident := readFile(t, outcome.Incident)
	for _, bad := range []string{"\x1b", "\r", "\u202e"} {
		if strings.Contains(incident, bad) {
			t.Errorf("the incident holds %q:\n%q", bad, incident)
		}
	}
	for _, want := range []string{`clear\u001b[2J\u000dovertype\u202e`, "line one\nline\\u001b[1mtwo"} {
		if !strings.Contains(incident, want) {
			t.Errorf("the incident lacks %q:\n%s", want, incident)
		}
	}
	if info, err := os.Stat(outcome.Incident); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("incident mode = %v, %v", info.Mode().Perm(), err)
	}
}
