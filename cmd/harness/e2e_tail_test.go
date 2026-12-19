package main

import "testing"

func TestTailPrintsTheEventsOfAFinishedRun(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(1), 0o644)
	stdout, _, _ := p.harness("run", "sheet.yaml")
	id := runID(t, stdout)
	tail, _, code := p.harness("tail", id)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	wantContains(t, "tail", tail, "run started", "[job]   launching job: ./job.sh run 1", "[fix] ok", "run ended: done")
	// -f on a finished run prints it and returns.
	followed, _, code := p.harness("tail", "-f")
	if code != 0 || followed != tail {
		t.Errorf("tail -f of a finished run: exit %d\n%s", code, followed)
	}
}

func TestTailFollowsARunUntilItEnds(t *testing.T) {
	p := newProject(t)
	p.write("sheet.yaml", longSheet(2), 0o644)
	run := p.start("run", "sheet.yaml")
	run.waitForOutput(t, "launching job")
	follower := p.start("tail", "-f")
	if code := follower.wait(t); code != 0 {
		t.Errorf("tail -f exit %d\n%s", code, follower.stdout.String())
	}
	wantContains(t, "tail -f", follower.stdout.String(), "launching job", "run ended: done")
	if code := run.wait(t); code != 0 {
		t.Errorf("run exit %d", code)
	}
}
