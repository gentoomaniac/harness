package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Phase is how far the launch of a container got (design.md §14). It is saved before each
// step, so a crash leaves a state that says what may exist.
type Phase string

// The phases, in order. In PhaseLaunching and PhaseStarted the command never ran: at most a
// created container exists (PhaseLaunching has no id yet). PhaseReleasing is saved before
// `podman start`: from then on the command may have run. PhaseEnded is saved once the outcome
// is read, before the container is removed.
const (
	PhaseLaunching Phase = "launching"
	PhaseStarted   Phase = "started"
	PhaseReleasing Phase = "releasing"
	PhaseRunning   Phase = "running"
	PhaseEnded     Phase = "ended"
)

// Outcome is what podman says about a container whose command ended.
type Outcome struct {
	ExitCode   int       `json:"exit_code"`
	OOMKilled  bool      `json:"oom_killed"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

// Attempt is the container of one attempt of a step, as state.json records it.
type Attempt struct {
	Phase   Phase  `json:"phase"`
	StepID  string `json:"step_id"`
	Attempt int    `json:"attempt"`
	// Owner is the run's owner id, Name the container's name and ID its full id (empty until
	// PhaseStarted). Only ID ever identifies a container to stop or remove.
	Owner string `json:"owner"`
	Name  string `json:"name"`
	ID    string `json:"id,omitempty"`
	// Image is the image id the container was created from.
	Image   string `json:"image"`
	LogPath string `json:"log_path"`
	// Abort is why the harness stopped the container (timeout, resource_limit, cancelled) and
	// is saved before the stop, so a resume knows the end was ours.
	Abort       string   `json:"abort,omitempty"`
	AbortDetail string   `json:"abort_detail,omitempty"`
	Outcome     *Outcome `json:"outcome,omitempty"`
}

// Limits are the resource controls an attempt asks for; Run checks the runtime applied them.
type Limits struct {
	MemoryBytes int64
	Pids        int
	CPUs        float64
}

// Spec describes one attempt to Lifecycle.Run.
type Spec struct {
	// Attempt carries the identity (step, number, owner, name, image, log path); Run sets the phase.
	Attempt Attempt
	// CreateArgs are the arguments of `podman create`, image and command last.
	CreateArgs []string
	Limits     Limits
	// Timeout of 0 means none; LogMax of 0 means no limit on the log's size.
	Timeout time.Duration
	LogMax  int64
}

// Result is how an attempt ended.
type Result struct {
	Attempt Attempt
	Outcome Outcome
	// TimedOut is true when the harness stopped the container for its timeout.
	TimedOut bool
	// LimitReason names the resource limit the harness stopped the container for ("log_max");
	// OOMKilled in Outcome is the runtime's own memory limit.
	LimitReason string
	// Removed is true when the container is gone; if false the attempt is still in state.json
	// for `harness sandbox clean`.
	Removed bool
}

// ErrUnavailable marks a failure to get a container running as asked: podman or the image is
// missing, or a limit did not take effect. The command did not run.
var ErrUnavailable = errors.New("sandbox unavailable")

// ErrUnconfirmed marks a container that may still run: its end could not be confirmed, so it
// stays recorded and the workspace is not safe from it until a resume or `harness sandbox
// clean` has dealt with it. It comes with ErrUnavailable.
var ErrUnconfirmed = errors.New("container end unconfirmed")

// Limit reasons and abort reasons written to the state.
const (
	LimitLogMax    = "log_max"
	AbortTimeout   = "timeout"
	AbortCancelled = "cancelled"
)

const (
	stopGraceSeconds = 10
	cleanupTimeout   = time.Minute
	cpuPeriod        = 100_000
	pageSize         = 4096
)

// Lifecycle runs and cleans up the containers of attempts.
type Lifecycle struct {
	Client Client
	// Save writes the attempt into state.json; it is called before every step that changes what
	// may exist.
	Save func(Attempt) error
	// CgroupRoot and ProcRoot are /sys/fs/cgroup and /proc; tests point them elsewhere.
	CgroupRoot, ProcRoot string
	// LogPoll is how often the log's size is looked at; default 250 ms.
	LogPoll time.Duration
	// Hook is called after each phase is saved; its error ends Run on the spot, as a crash
	// would. Tests only.
	Hook func(Phase) error
}

func (l Lifecycle) logPoll() time.Duration {
	if l.LogPoll > 0 {
		return l.LogPoll
	}
	return 250 * time.Millisecond
}

// checkpoint saves the attempt in phase and calls the test hook.
func (l Lifecycle) checkpoint(a *Attempt, phase Phase) error {
	a.Phase = phase
	if err := l.Save(*a); err != nil {
		return fmt.Errorf("save the container's state: %w", err)
	}
	if l.Hook != nil {
		return l.Hook(phase)
	}
	return nil
}

// Run creates, limits, starts and waits for the container of one attempt, then reads its
// outcome, saves it and removes the container. See design.md §14 for the phases. A failure to
// launch is ErrUnavailable with the container removed; a cancelled ctx stops the container and
// returns ctx.Err().
func (l Lifecycle) Run(ctx context.Context, spec Spec) (Result, error) {
	a := spec.Attempt
	if err := l.checkpoint(&a, PhaseLaunching); err != nil {
		return Result{Attempt: a}, err
	}
	id, err := l.Client.Create(ctx, spec.CreateArgs)
	if err != nil {
		return l.createFailed(ctx, a, err)
	}
	a.ID = id
	if err := l.checkpoint(&a, PhaseStarted); err != nil {
		return Result{Attempt: a}, err
	}

	if err := l.initAndVerify(ctx, id, spec.Limits); err != nil {
		return l.discard(a), err
	}
	if err := l.checkpoint(&a, PhaseReleasing); err != nil {
		return Result{Attempt: a}, err
	}
	releasedAt := time.Now()
	// The step's deadline holds from before the start: a start call that hangs must not hold
	// enforcement off (the runtime may have started the command meanwhile).
	startCtx, cancelStart := ctx, context.CancelFunc(func() {})
	if spec.Timeout > 0 {
		startCtx, cancelStart = context.WithDeadline(ctx, releasedAt.Add(spec.Timeout))
	}
	err = l.Client.Start(startCtx, id)
	cancelStart()
	if err != nil {
		return l.startFailed(ctx, a, err, spec.Timeout)
	}
	if err := l.checkpoint(&a, PhaseRunning); err != nil {
		return Result{Attempt: a}, err
	}

	result := Result{Attempt: a}
	waitErr := l.wait(ctx, &result, spec, releasedAt)
	// The command can end between two looks at the log, with the log over its limit.
	if result.LimitReason == "" && spec.LogMax > 0 && logSize(spec.Attempt.LogPath) > spec.LogMax {
		result.LimitReason = LimitLogMax
	}
	return l.finish(ctx, result, waitErr, spec.Timeout)
}

// createFailed deals with a `podman create` that returned an error: it may have made the
// container all the same (a cancelled context, a timeout after the container was made). The
// record of the attempt stays until a lookup by its exact name finds nothing or the container
// found there, which must carry this run's owner label, is removed.
func (l Lifecycle) createFailed(ctx context.Context, a Attempt, createErr error) (Result, error) {
	cleanup, cancel := cleanupContext()
	defer cancel()
	_, confirmErr := l.Abandon(cleanup, a)
	result := Result{Attempt: a, Removed: confirmErr == nil}
	switch {
	case ctx.Err() != nil:
		return result, ctx.Err()
	case confirmErr != nil:
		return result, fmt.Errorf("%w: create the container: %v (and a container of this name could not be ruled out: %v)", ErrUnavailable, createErr, confirmErr)
	}
	return result, fmt.Errorf("%w: create the container: %v", ErrUnavailable, createErr)
}

// startFailed deals with a `podman start` that returned an error: the command may have run all
// the same (a timeout or a cancelled context after the process was made). Only a container
// confirmed never to have started is discarded; any other is stopped, its outcome saved and then
// removed, like one that ended, and one that cannot be looked at is kept.
func (l Lifecycle) startFailed(ctx context.Context, a Attempt, startErr error, timeout time.Duration) (Result, error) {
	startErr = fmt.Errorf("%w: start the container: %v", ErrUnavailable, startErr)
	cleanup, cancel := cleanupContext()
	defer cancel()
	container, err := l.Client.Inspect(cleanup, a.ID)
	if err == nil && !container.Ran() && (container.Status == "created" || container.Status == "initialized") {
		return l.discard(a), startErr
	}
	return l.finish(ctx, Result{Attempt: a}, startErr, timeout)
}

// discard removes a container that never ran and returns the result for it.
func (l Lifecycle) discard(a Attempt) Result {
	cleanup, cancel := cleanupContext()
	defer cancel()
	removed := l.Client.Remove(cleanup, a.ID) == nil
	return Result{Attempt: a, Removed: removed}
}

// initAndVerify has the runtime create the container's cgroup and checks that every limit asked
// for is in effect before the command can run.
func (l Lifecycle) initAndVerify(ctx context.Context, id string, want Limits) error {
	if err := l.Client.Init(ctx, id); err != nil {
		return fmt.Errorf("%w: init the container: %v", ErrUnavailable, err)
	}
	created, err := l.Client.Inspect(ctx, id)
	if err != nil {
		return fmt.Errorf("%w: inspect the container: %v", ErrUnavailable, err)
	}
	if err := l.verifyLimits(created.Pid, want); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}

// waited is the answer of `podman wait`.
type waited struct {
	code int
	err  error
}

// wait blocks until the container ends or the harness has to stop it, and fills result with
// why. releasedAt is when the harness asked podman to start the container. It returns
// ctx.Err() when ctx ended first.
func (l Lifecycle) wait(ctx context.Context, result *Result, spec Spec, releasedAt time.Time) error {
	id := result.Attempt.ID
	waitCtx, stopWaiting := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWaiting()
	ended := make(chan waited, 1)
	go func() {
		code, err := l.Client.Wait(waitCtx, id)
		ended <- waited{code, err}
	}()

	var deadline <-chan time.Time
	if spec.Timeout > 0 {
		timer := time.NewTimer(l.timeLeft(ctx, id, spec.Timeout, releasedAt))
		defer timer.Stop()
		deadline = timer.C
	}
	poll := time.NewTicker(l.logPoll())
	defer poll.Stop()

	for {
		select {
		case done := <-ended:
			return done.err
		case <-deadline:
			result.TimedOut = true
			return l.stopAndWait(result, AbortTimeout, fmt.Sprintf("timed out after %s", spec.Timeout), ended)
		case <-ctx.Done():
			if err := l.stopAndWait(result, AbortCancelled, "the harness was interrupted", ended); err != nil {
				return err
			}
			return ctx.Err()
		case <-poll.C:
			if spec.LogMax > 0 && logSize(spec.Attempt.LogPath) > spec.LogMax {
				result.LimitReason = LimitLogMax
				detail := fmt.Sprintf("the log grew past %d bytes", spec.LogMax)
				return l.stopAndWait(result, "resource_limit", detail, ended)
			}
		}
	}
}

// timeLeft is what remains of timeout counted from the start time podman reports for the
// container, not from when the harness got round to waiting: the saves and calls in between
// would otherwise add to the command's time. When podman cannot say, the time just before the
// harness asked it to start is the origin: never later than the real start, so never a fresh timeout.
func (l Lifecycle) timeLeft(ctx context.Context, id string, timeout time.Duration, releasedAt time.Time) time.Duration {
	origin := releasedAt
	// The look at podman is cut off at the deadline counted from releasedAt, so it cannot hold
	// enforcement off.
	ctx, cancel := context.WithDeadline(ctx, releasedAt.Add(timeout))
	defer cancel()
	if started, err := l.Client.Inspect(ctx, id); err == nil && started.Ran() {
		origin = started.StartedAt
	}
	return max(0, time.Until(origin.Add(timeout)))
}

// stopAndWait saves the abort intent, stops the container (SIGTERM, SIGKILL after the grace)
// and waits for `podman wait` to report it.
func (l Lifecycle) stopAndWait(result *Result, abort, detail string, ended <-chan waited) error {
	result.Attempt.Abort, result.Attempt.AbortDetail = abort, detail
	if err := l.Save(result.Attempt); err != nil {
		return fmt.Errorf("save the container's state: %w", err)
	}
	cleanup, cancel := cleanupContext()
	defer cancel()
	if err := l.Client.Stop(cleanup, result.Attempt.ID, stopGraceSeconds); err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("stop the container: %w", err)
	}
	select {
	case done := <-ended:
		return done.err
	case <-cleanup.Done():
		return errors.New("the stopped container did not report its end")
	}
}

// finish reads the outcome of the container, saves it, restricts the log and removes the
// container. waitErr is why waiting ended abnormally, if it did; the outcome is saved before
// the container is removed, and without an outcome the container and its record stay (a resume
// stops and removes it): its removal would destroy the only evidence of how the command ended.
func (l Lifecycle) finish(ctx context.Context, result Result, waitErr error, timeout time.Duration) (Result, error) {
	cleanup, cancel := cleanupContext()
	defer cancel()
	a := &result.Attempt

	container, err := l.Client.Inspect(cleanup, a.ID)
	if err != nil {
		// Nothing is known about the container, so it may still run: ask it to stop anyway (by
		// its recorded id, which is always ours) before giving up on the outcome. The record
		// stays either way; a resume confirms the end and removes it.
		// A fresh context: the failed inspect may have used up the first one.
		stopCtx, stopCancel := cleanupContext()
		defer stopCancel()
		if stopErr := l.Client.Stop(stopCtx, a.ID, stopGraceSeconds); stopErr != nil && !errors.Is(stopErr, ErrNotFound) {
			err = errors.Join(err, fmt.Errorf("stop: %w", stopErr))
		}
		return result, errors.Join(waitErr, fmt.Errorf("%w: %w: inspect the ended container %.12s, which is kept and may still run (`harness resume` or `harness sandbox clean` removes it): %v", ErrUnavailable, ErrUnconfirmed, a.ID, err))
	}
	// A failed wait or stop says nothing about the container: it may still run. Only a status
	// the runtime reports as ended lets the record go and the workspace be admitted to others.
	if !container.Stopped() {
		if err := l.Client.Stop(cleanup, a.ID, stopGraceSeconds); err != nil && !errors.Is(err, ErrNotFound) {
			waitErr = errors.Join(waitErr, fmt.Errorf("stop the container: %w", err))
		}
		if container, err = l.Client.Inspect(cleanup, a.ID); err != nil || !container.Stopped() {
			why := fmt.Sprintf("its status is %q", container.Status)
			if err != nil {
				why = "inspecting it failed: " + err.Error()
			}
			return result, errors.Join(waitErr, fmt.Errorf("%w: %w: the container %.12s may still run (%s); it stays recorded and blocks other runs in this workspace (`harness resume` or `harness sandbox clean` removes it)", ErrUnavailable, ErrUnconfirmed, a.ID, why))
		}
	}
	a.Outcome = &Outcome{ExitCode: container.ExitCode, OOMKilled: container.OOMKilled, StartedAt: container.StartedAt, FinishedAt: container.FinishedAt}
	result.Outcome = *a.Outcome
	// Whether the command met its deadline is the runtime's word, not the order in which the
	// timer and `podman wait` happened to be noticed: a command that finished in time is not
	// timed out, one that ended after its deadline is.
	if timeout > 0 && (a.Abort == "" || a.Abort == AbortTimeout) && container.Ran() && !container.FinishedAt.IsZero() {
		result.TimedOut = container.FinishedAt.After(container.StartedAt.Add(timeout))
	}
	if err := l.checkpoint(a, PhaseEnded); err != nil {
		return result, err
	}
	if err := os.Chmod(a.LogPath, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		waitErr = errors.Join(waitErr, err)
	}
	if err := l.Client.Remove(cleanup, a.ID); err != nil {
		return result, errors.Join(waitErr, fmt.Errorf("remove the container: %w", err))
	}
	result.Removed = true
	if waitErr != nil {
		return result, waitErr
	}
	return result, ctx.Err()
}

func cleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), cleanupTimeout)
}

func logSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// verifyLimits reads the cgroup files of the container's init process and requires the values
// that were asked for: the configuration of a created container alone doesn't prove the
// runtime applied them.
func (l Lifecycle) verifyLimits(pid int, want Limits) error {
	if pid <= 0 {
		return errors.New("the initialized container has no process to read its cgroup from")
	}
	procRoot, cgroupRoot := l.ProcRoot, l.CgroupRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	if cgroupRoot == "" {
		cgroupRoot = "/sys/fs/cgroup"
	}
	membership, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return fmt.Errorf("read the container's cgroup: %w", err)
	}
	var cgroup string
	for _, line := range strings.Split(string(membership), "\n") {
		if path, found := strings.CutPrefix(line, "0::"); found {
			cgroup = path
		}
	}
	if cgroup == "" {
		return errors.New("the container is not in a cgroup v2 hierarchy")
	}
	read := func(file string) (string, error) {
		content, err := os.ReadFile(filepath.Join(cgroupRoot, cgroup, file))
		if err != nil {
			return "", fmt.Errorf("read %s of the container's cgroup (is the controller delegated to your user?): %w", file, err)
		}
		return strings.TrimSpace(string(content)), nil
	}

	memory, err := read("memory.max")
	if err != nil {
		return err
	}
	// The kernel rounds a memory limit down to whole pages.
	if got, err := strconv.ParseInt(memory, 10, 64); err != nil || got > want.MemoryBytes || got <= want.MemoryBytes-pageSize {
		return fmt.Errorf("memory.max is %q, want %d", memory, want.MemoryBytes)
	}
	pids, err := read("pids.max")
	if err != nil {
		return err
	}
	if pids != strconv.Itoa(want.Pids) {
		return fmt.Errorf("pids.max is %q, want %d", pids, want.Pids)
	}
	cpu, err := read("cpu.max")
	if err != nil {
		return err
	}
	if wantCPU := fmt.Sprintf("%d %d", int64(want.CPUs*cpuPeriod+0.5), cpuPeriod); cpu != wantCPU {
		return fmt.Errorf("cpu.max is %q, want %q", cpu, wantCPU)
	}
	return nil
}

// Abandon removes what a crashed attempt may have left, by the id the state recorded (design.md
// §14, resume). The command of an attempt that was not finished is not run again by this: the
// step starts a new attempt. It returns a sentence for the run's events, and an error when the
// container could not be removed or, for a crash before the id was saved, when the name belongs
// to a container that is not ours.
func (l Lifecycle) Abandon(ctx context.Context, a Attempt) (string, error) {
	id := a.ID
	if a.Phase == PhaseLaunching && id == "" {
		found, err := l.Client.Inspect(ctx, a.Name)
		switch {
		case errors.Is(err, ErrNotFound):
			return "no container was created", nil
		case err != nil:
			return "", err
		case found.Labels["harness.owner"] != a.Owner || found.Status != "created":
			return "", fmt.Errorf("a container named %s exists that is not this run's unstarted one (owner %q, status %s); it was left alone, remove it yourself if it is yours to remove", a.Name, found.Labels["harness.owner"], found.Status)
		}
		id = found.ID
	}
	if id == "" {
		return "", fmt.Errorf("the state names no container id for %s", a.Name)
	}

	container, err := l.Client.Inspect(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return "the container was already gone", nil
	}
	if err != nil {
		return "", err
	}
	note := "container " + container.Status
	if container.Status == "running" {
		if err := l.Client.Stop(ctx, id, stopGraceSeconds); err != nil && !errors.Is(err, ErrNotFound) {
			return "", fmt.Errorf("stop the container: %w", err)
		}
	}
	if err := l.Client.Remove(ctx, id); err != nil {
		return "", fmt.Errorf("remove the container: %w", err)
	}
	return note + ", removed", nil
}
