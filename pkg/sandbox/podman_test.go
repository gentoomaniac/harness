package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseSize(t *testing.T) {
	tests := []struct {
		in   string
		want int64
		bad  bool
	}{
		{"1G", 1 << 30, false},
		{"512m", 512 << 20, false},
		{"64K", 64 << 10, false},
		{"2GiB", 2 << 30, false},
		{"100", 100, false},
		{" 8G ", 8 << 30, false},
		{"", 0, true},
		{"0", 0, true},
		{"-1G", 0, true},
		{"G", 0, true},
		{"1.5G", 0, true},
		{"1X", 0, true},
		{"9999999999T", 0, true},
	}
	for _, tt := range tests {
		got, err := ParseSize(tt.in)
		if (err != nil) != tt.bad || got != tt.want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d, bad=%v", tt.in, got, err, tt.want, tt.bad)
		}
	}
}

func TestClientRefusesAnythingButFullIDs(t *testing.T) {
	runner := &fakeRunner{}
	client := Client{Runner: runner}
	for _, id := range []string{"", "harness-owner-step-1", "0123abcd", strings.ToUpper(testID), testID + "0"} {
		if err := client.Stop(context.Background(), id, 10); err == nil {
			t.Errorf("Stop(%q) = nil, want a refusal", id)
		}
		if err := client.Remove(context.Background(), id); err == nil {
			t.Errorf("Remove(%q) = nil, want a refusal", id)
		}
		if _, err := client.Wait(context.Background(), id); err == nil {
			t.Errorf("Wait(%q) = nil, want a refusal", id)
		}
	}
	if len(runner.calls) != 0 {
		t.Errorf("podman was called: %s", runner)
	}
}

func TestClientCalls(t *testing.T) {
	runner := &fakeRunner{answer: func(args []string) (Output, error) {
		switch args[0] {
		case "create":
			return Output{Stdout: []byte(testID + "\n")}, nil
		case "wait":
			return Output{Stdout: []byte("3\n")}, nil
		}
		return Output{}, nil
	}}
	client := Client{Runner: runner}
	ctx := context.Background()

	id, err := client.Create(ctx, []string{"--name", "x", "image"})
	if err != nil || id != testID {
		t.Fatalf("Create = %q, %v", id, err)
	}
	if code, err := client.Wait(ctx, id); err != nil || code != 3 {
		t.Errorf("Wait = %d, %v; want 3", code, err)
	}
	if err := client.Stop(ctx, id, 10); err != nil {
		t.Fatal(err)
	}
	if err := client.Remove(ctx, id); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"create --name x image", "wait " + testID, "stop --time 10 " + testID, "rm --force --time 0 " + testID,
	}
	if got := strings.Split(runner.String(), "\n"); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls:\n%s\nwant:\n%s", runner, strings.Join(want, "\n"))
	}
}

func TestClientCreateRejectsOddOutput(t *testing.T) {
	runner := &fakeRunner{answer: func([]string) (Output, error) { return Output{Stdout: []byte("a warning\n")}, nil }}
	if _, err := (Client{Runner: runner}).Create(context.Background(), []string{"image"}); err == nil {
		t.Error("Create accepted a line that is not an id")
	}
}

func TestClientErrors(t *testing.T) {
	runner := &fakeRunner{answer: func(args []string) (Output, error) {
		if args[0] == "container" {
			return Output{ExitCode: 125, Stderr: []byte(`Error: no such container "x"`)}, nil
		}
		return Output{ExitCode: 125, Stderr: []byte("Error: boom")}, nil
	}}
	client := Client{Runner: runner}
	if _, err := client.Inspect(context.Background(), "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Inspect of a missing container: %v, want ErrNotFound", err)
	}
	err := client.Start(context.Background(), testID)
	if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Start error = %v, want podman's message", err)
	}
}

func TestInspectParses(t *testing.T) {
	const output = `[{"Id":"` + testID + `","Name":"harness-a-b-1","Image":"abc",
	  "State":{"Status":"exited","Pid":0,"ExitCode":137,"OOMKilled":true,"StartedAt":"2026-12-20T09:28:40.339762688+01:00","FinishedAt":"2026-12-20T09:28:41+01:00"},
	  "Config":{"Labels":{"harness.owner":"a"}}}]`
	runner := &fakeRunner{answer: func([]string) (Output, error) { return Output{Stdout: []byte(output)}, nil }}
	got, err := Client{Runner: runner}.Inspect(context.Background(), testID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != testID || got.Status != "exited" || got.ExitCode != 137 || !got.OOMKilled || !got.Ran() || got.Labels["harness.owner"] != "a" || got.Name != "harness-a-b-1" {
		t.Errorf("Inspect = %+v", got)
	}
}
