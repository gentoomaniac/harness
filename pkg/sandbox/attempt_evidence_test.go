package sandbox

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// A create that failed may still have made the container: the record is kept until the exact
// name is looked up and nothing, or an unstarted container of this run, is there.
func TestRunKeepsTheLaunchingRecordUntilAbsenceIsConfirmed(t *testing.T) {
	t.Run("the container exists and is removed", func(t *testing.T) {
		h := newHarness(t)
		h.pod.createErr = "Error: context deadline exceeded"
		h.pod.status, h.pod.labels = "created", map[string]string{"harness.owner": "owner"}
		result, err := h.life.Run(context.Background(), h.spec)
		if !errors.Is(err, ErrUnavailable) || !result.Removed || !h.pod.called("rm") {
			t.Errorf("result = %+v, %v\n%s", result, err, h.pod)
		}
	})
	t.Run("the lookup fails", func(t *testing.T) {
		h := newHarness(t)
		h.pod.createErr = "Error: boom"
		h.pod.answer = func(args []string) (Output, error) {
			if args[0] == "container" {
				return Output{ExitCode: 125, Stderr: []byte("Error: the storage is unreachable")}, nil
			}
			return h.pod.handle(args)
		}
		result, err := h.life.Run(context.Background(), h.spec)
		if !errors.Is(err, ErrUnavailable) || result.Removed || result.Attempt.Phase != PhaseLaunching {
			t.Errorf("result = %+v, %v; want the launching record kept", result, err)
		}
	})
	t.Run("another run's container has the name", func(t *testing.T) {
		h := newHarness(t)
		h.pod.createErr = "Error: the container name is in use"
		h.pod.status, h.pod.labels = "created", map[string]string{"harness.owner": "someone-else"}
		result, _ := h.life.Run(context.Background(), h.spec)
		if result.Removed || h.pod.called("rm") {
			t.Errorf("result = %+v\n%s", result, h.pod)
		}
	})
}

// Without the outcome the container is the only evidence of how the command ended: it is kept,
// and the attempt is not marked ended.
func TestRunKeepsTheContainerWhenItsOutcomeCannotBeRead(t *testing.T) {
	h := newHarness(t)
	h.pod.answer = func(args []string) (Output, error) {
		if args[0] == "container" && h.pod.called("wait") {
			return Output{ExitCode: 125, Stderr: []byte("Error: the storage is unreachable")}, nil
		}
		return h.pod.handle(args)
	}
	go func() { time.Sleep(20 * time.Millisecond); h.pod.end() }()
	result, err := h.life.Run(context.Background(), h.spec)
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrUnconfirmed) || !strings.Contains(err.Error(), "kept") || result.Removed {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if h.pod.called("rm") {
		t.Errorf("the container was removed without its outcome\n%s", h.pod)
	}
	if last := h.saved[len(h.saved)-1]; last.Phase != PhaseRunning || last.Outcome != nil {
		t.Errorf("last saved attempt = %+v", last)
	}
}

// Whether a command met its deadline is judged by when it finished, not by whether the timer or
// `podman wait` was seen first.
func TestRunJudgesTheDeadlineByTheFinishTime(t *testing.T) {
	tests := []struct {
		name         string
		runFor       time.Duration
		endAfter     time.Duration
		wantTimedOut bool
	}{
		{"finished in time, the timer fired first", time.Millisecond, 0, false},
		{"finished late, wait was seen first", time.Second, 5 * time.Millisecond, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.spec.Timeout = 30 * time.Millisecond
			h.pod.runFor = tt.runFor
			if tt.endAfter > 0 {
				go func() { time.Sleep(tt.endAfter); h.pod.end() }()
			}
			result, err := h.life.Run(context.Background(), h.spec)
			if err != nil || result.TimedOut != tt.wantTimedOut {
				t.Errorf("TimedOut = %v, %v; want %v", result.TimedOut, err, tt.wantTimedOut)
			}
		})
	}
}

// The command's time counts from the start podman reports: time spent before the harness began
// to wait is not the command's.
func TestRunCountsTheTimeoutFromTheReportedStart(t *testing.T) {
	h := newHarness(t)
	h.spec.Timeout = 10 * time.Second
	h.pod.answer = func(args []string) (Output, error) {
		if args[0] == "start" {
			out, err := h.pod.handle(args)
			h.pod.mu.Lock()
			h.pod.startedAt = time.Now().Add(-10 * time.Second) // as if the start was reported long ago
			h.pod.mu.Unlock()
			return out, err
		}
		return h.pod.handle(args)
	}
	started := time.Now()
	result, err := h.life.Run(context.Background(), h.spec)
	if err != nil || !result.TimedOut || time.Since(started) > 5*time.Second {
		t.Errorf("result = %+v, %v after %s", result, err, time.Since(started))
	}
}

// The command can end, with a big log, between two looks at the log.
func TestRunChecksTheLogSizeOnceMoreWhenTheCommandEnded(t *testing.T) {
	h := newHarness(t)
	h.life.LogPoll = time.Hour
	h.spec.LogMax = 10
	if err := os.WriteFile(h.spec.Attempt.LogPath, []byte(strings.Repeat("x", 100)), 0o640); err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(20 * time.Millisecond); h.pod.end() }()
	result, err := h.life.Run(context.Background(), h.spec)
	if err != nil || result.LimitReason != LimitLogMax || h.pod.called("stop") {
		t.Errorf("result = %+v, %v", result, err)
	}
}
