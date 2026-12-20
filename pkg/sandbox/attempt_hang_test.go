package sandbox

import (
	"context"
	"errors"
	"testing"
	"time"
)

// hangingRunner passes every call to inner and then, for the calls hang selects, blocks until the
// call's context ends, as a podman that does not answer would.
type hangingRunner struct {
	inner Runner
	hang  func(args []string) bool
}

func (r hangingRunner) Podman(ctx context.Context, args ...string) (Output, error) {
	out, err := r.inner.Podman(ctx, args...)
	if r.hang(args) {
		<-ctx.Done()
		return Output{}, ctx.Err()
	}
	return out, err
}

func TestClientEndsACallThatDoesNotAnswer(t *testing.T) {
	client := Client{Runner: hangingRunner{&fakeRunner{}, func([]string) bool { return true }}, CallTimeout: 20 * time.Millisecond}
	began := time.Now()
	if err := client.Start(context.Background(), testID); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Start = %v, want the deadline", err)
	}
	if _, err := client.Inspect(context.Background(), testID); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Inspect = %v, want the deadline", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the calls took %s", took)
	}
}

// A `podman start` that never returns may have started the command: the step's timeout counts
// from before the call, so the container is stopped at its deadline all the same.
func TestRunStopsAContainerWhoseStartCallHangs(t *testing.T) {
	h := newHarness(t)
	h.life.Client.Runner = hangingRunner{h.pod, func(args []string) bool { return args[0] == "start" }}
	h.spec.Timeout = 100 * time.Millisecond

	began := time.Now()
	result, err := h.life.Run(context.Background(), h.spec)
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("Run took %s: the hung start held the deadline off", took)
	}
	if !h.pod.called("stop") || !result.Removed || !result.TimedOut {
		t.Errorf("result = %+v\n%s", result, h.pod)
	}
}
