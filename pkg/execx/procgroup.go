package execx

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	zlog "github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

// groupLeader is the first process of a command, started with Setpgid, so its PID is also the
// process group ID. Signalling "the group" is only safe while the leader has not been reaped:
// once it is, the kernel may hand its PID (and so the group ID) to an unrelated process. The
// leader is therefore waited for without being reaped (it stays a zombie and keeps the ID),
// the group is killed, and only then is it reaped.
type groupLeader struct {
	pid  int
	proc *os.Process

	mu     sync.Mutex
	reaped bool
	// degraded is set when the leader's exit can't be observed without reaping it. Signals
	// then go to the leader alone, through os.Process (a pidfd on Linux, so a reaped and
	// reused PID is never hit), and the rest of the group is not signalled. Known limit: on a
	// kernel without pidfd support (before Linux 5.4) os.Process falls back to plain PIDs, so a
	// signal racing the fallback reap could still hit a reused leader PID.
	degraded bool
}

func newGroupLeader(proc *os.Process) *groupLeader {
	return &groupLeader{pid: proc.Pid, proc: proc}
}

// signal sends sig to the whole group, unless the leader is already reaped. In degraded mode
// it signals only the leader.
func (g *groupLeader) signal(sig syscall.Signal) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.reaped:
	case g.degraded:
		_ = g.proc.Signal(sig)
	default:
		_ = syscall.Kill(-g.pid, sig)
	}
}

// waitForLeaderExit blocks until the process pid has exited, without reaping it. A variable
// only so tests can make it fail.
var waitForLeaderExit = defaultWaitForLeaderExit

func defaultWaitForLeaderExit(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// killGroupAfterLeaderExit blocks until the leader has exited, kills what is left of its group
// (children that outlived it) and marks the leader as reaped-to-be. The caller reaps it next
// with cmd.Wait. It returns false, killing nothing, if the exit could not be observed (say, a
// sandbox forbids waitid): the caller's cmd.Wait then reaps the leader on its own, and the
// group ID may be reused by then, so signalling it would be unsafe. Before returning it puts
// the leader in degraded mode, so a timeout or a forwarded signal still reaches the leader
// but never the (possibly reused) group ID.
func (g *groupLeader) killGroupAfterLeaderExit() (cleaned bool) {
	if err := waitForLeaderExit(g.pid); err != nil {
		zlog.Warn().Err(err).Int("pid", g.pid).Msg("cannot observe the leader's exit; its process group is not cleaned up")
		g.mu.Lock()
		g.degraded = true
		g.mu.Unlock()
		return false
	}
	g.signal(syscall.SIGKILL)
	g.mu.Lock()
	g.reaped = true
	g.mu.Unlock()
	return true
}

// gitProgramName is the basename that makes buildEnv add the git environment.
const gitProgramName = "git"

// buildEnv returns the environment of a command: this process's, plus extra, and for git the
// settings of gitEnv (last, so nothing overrides them) without the gitEnvUnset variables.
func buildEnv(argv, extra []string) []string {
	env := append(os.Environ(), extra...)
	if len(argv) == 0 || filepath.Base(argv[0]) != gitProgramName {
		return env
	}
	kept := env[:0:0]
	for _, entry := range env {
		if !isUnsetForGit(entry) {
			kept = append(kept, entry)
		}
	}
	return append(kept, gitEnv...)
}

func isUnsetForGit(entry string) bool {
	for _, name := range gitEnvUnset {
		if strings.HasPrefix(entry, name+"=") {
			return true
		}
	}
	return false
}
