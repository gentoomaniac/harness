package execx

import (
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestServiceStopEndsAServerThatIgnoresStdin(t *testing.T) {
	serviceGrace = 100 * time.Millisecond
	// The shell starts a grandchild, prints its PID and then ignores everything.
	service, err := StartService([]string{"sh", "-c", "sleep 60 & echo $!; trap '' TERM; while :; do sleep 1; done"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 32)
	n, err := service.Stdout.Read(line)
	if err != nil {
		t.Fatal(err)
	}
	grandchild, err := strconv.Atoi(strings.TrimSpace(string(line[:n])))
	if err != nil {
		t.Fatal(err)
	}

	service.Stop()

	deadline := time.Now().Add(2 * time.Second)
	for processAlive(grandchild) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if processAlive(grandchild) {
		_ = syscall.Kill(grandchild, syscall.SIGKILL)
		t.Fatal("the grandchild outlived Stop")
	}
}

func TestServiceStopWaitsForAServerThatEndsOnStdinClose(t *testing.T) {
	service, err := StartService([]string{"cat"}, "", []string{"X=1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(service.Stdin, "hello\n"); err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 6)
	if _, err := io.ReadFull(service.Stdout, line); err != nil || string(line) != "hello\n" {
		t.Fatalf("read %q, %v", line, err)
	}
	start := time.Now()
	service.Stop()
	if time.Since(start) > time.Second {
		t.Errorf("Stop took %s for a server that ends on EOF", time.Since(start))
	}
}

func TestStartServiceReportsAMissingProgram(t *testing.T) {
	if _, err := StartService([]string{"/nonexistent/server"}, os.TempDir(), nil); err == nil {
		t.Fatal("no error")
	}
	if _, err := StartService(nil, "", nil); err == nil {
		t.Fatal("no error for an empty command")
	}
}
