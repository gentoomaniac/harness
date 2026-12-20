package execx

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// serviceGrace is how long a service may take to end after its stdin was closed, and again
// after SIGTERM, before the next, harder step. A variable only so tests can shorten it.
var serviceGrace = 2 * time.Second

// Service is a long-lived child that talks over pipes (an MCP server on stdio). Like a command
// of Run it is started without a shell and in its own process group, and whatever is left of
// the group is killed when the service ends or is stopped. Its standard error is discarded.
type Service struct {
	// Stdin and Stdout are the child's pipes; Stop closes both.
	Stdin  io.WriteCloser
	Stdout io.ReadCloser

	leader *groupLeader
	ended  chan struct{}
}

// StartService starts argv in dir with env ("KEY=value") added to the environment of this
// process. The error is for a program that cannot be started.
func StartService(argv []string, dir string, env []string) (*Service, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = buildEnv(argv, env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", argv[0], err)
	}
	service := &Service{Stdin: stdin, Stdout: stdout, leader: newGroupLeader(cmd.Process), ended: make(chan struct{})}
	go func() {
		service.leader.killGroupAfterLeaderExit()
		_ = cmd.Wait()
		close(service.ended)
	}()
	return service, nil
}

// Kill ends the service at once: the whole group gets SIGKILL and stdin is closed, so a
// write to a server that stopped reading fails instead of blocking for good. It does not wait;
// Stop does.
func (s *Service) Kill() {
	s.leader.signal(syscall.SIGKILL)
	_ = s.Stdin.Close()
}

// Stop ends the service: it closes stdin, which a well-behaved server takes as the end, then
// sends SIGTERM and finally SIGKILL to the whole group, each after serviceGrace. It returns
// when the leader is gone and its group killed.
func (s *Service) Stop() {
	_ = s.Stdin.Close()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		select {
		case <-s.ended:
			return
		case <-time.After(serviceGrace):
			s.leader.signal(sig)
		}
	}
	<-s.ended
}
