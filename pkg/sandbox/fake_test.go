package sandbox

import (
	"context"
	"strings"
	"sync"
)

// fakeRunner is a Runner that answers from a function and records every call.
type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	// answer returns the output for one call; nil means exit code 0 with no output.
	answer func(args []string) (Output, error)
}

func (f *fakeRunner) Podman(_ context.Context, args ...string) (Output, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	answer := f.answer
	f.mu.Unlock()
	if answer == nil {
		return Output{}, nil
	}
	return answer(args)
}

// verbs are the first words of the recorded calls ("container inspect" counts as "inspect").
func (f *fakeRunner) verbs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var verbs []string
	for _, call := range f.calls {
		verb := call[0]
		if verb == "container" {
			verb = call[1]
		}
		verbs = append(verbs, verb)
	}
	return verbs
}

func (f *fakeRunner) called(verb string) bool {
	for _, got := range f.verbs() {
		if got == verb {
			return true
		}
	}
	return false
}

func (f *fakeRunner) String() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	lines := make([]string, len(f.calls))
	for i, call := range f.calls {
		lines[i] = strings.Join(call, " ")
	}
	return strings.Join(lines, "\n")
}

// testID is a container id that passes the full-id check.
const testID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
