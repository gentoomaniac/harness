package main

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// background is a harness process started in the project's folder; its output is collected.
type background struct {
	cmd    *exec.Cmd
	stdout *syncBuffer
}

// syncBuffer is a bytes.Buffer that can be read while a process writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// start runs the binary without waiting; the test must call wait.
func (p *project) start(args ...string) *background {
	p.t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = p.dir
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	return &background{cmd: cmd, stdout: out}
}

// wait returns the exit code once the process ends.
func (b *background) wait(t *testing.T) int {
	t.Helper()
	err := b.cmd.Wait()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exitErr):
		return exitErr.ExitCode()
	default:
		t.Fatal(err)
		return -1
	}
}

// waitForOutput polls until the process has printed fragment.
func (b *background) waitForOutput(t *testing.T, fragment string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(b.stdout.String(), fragment) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q in the output after 20 s:\n%s", fragment, b.stdout.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
