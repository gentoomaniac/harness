package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// maxPodmanOutput caps what the harness keeps of each output stream of one podman call.
const maxPodmanOutput = 1 << 20

// Output is what one podman call printed and how it ended.
type Output struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Runner runs `podman` with args. A podman that ends with a non-zero exit code is not an error
// here (ExitCode says it); the error is for a podman that cannot be started or a cancelled
// context. Tests give the Client a fake one.
type Runner interface {
	Podman(ctx context.Context, args ...string) (Output, error)
}

// ExecRunner runs the real podman binary, without a shell and with its output capped.
type ExecRunner struct {
	// Binary is the podman command; empty means "podman" from PATH.
	Binary string
}

// Podman implements Runner.
func (r ExecRunner) Podman(ctx context.Context, args ...string) (Output, error) {
	binary := r.Binary
	if binary == "" {
		binary = "podman"
	}
	var stdout, stderr cappedBuffer
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	out := Output{Stdout: stdout.buf.Bytes(), Stderr: stderr.buf.Bytes()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr) && ctx.Err() == nil:
		out.ExitCode = exitErr.ExitCode()
	case ctx.Err() != nil:
		return out, ctx.Err()
	default:
		return out, fmt.Errorf("run %s: %w", binary, err)
	}
	return out, nil
}

// cappedBuffer keeps the first maxPodmanOutput bytes written to it and drops the rest.
type cappedBuffer struct{ buf bytes.Buffer }

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := maxPodmanOutput - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// ErrNotFound is returned for a container or image podman does not know.
var ErrNotFound = errors.New("not found")

// fullID is the id podman prints for a container: 64 hex digits. Containers are only ever
// stopped or removed by such an id, never by a name or a prefix that could match another one.
var fullID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Client is the harness's view of podman: the few calls it needs.
type Client struct {
	Runner Runner
	// CallTimeout bounds every podman call but `wait`; zero means DefaultCallTimeout. A call that
	// hangs is an error of its phase, like any other. `stop` gets its grace period and half of this.
	CallTimeout time.Duration
}

// DefaultCallTimeout is how long one podman call may take (create, init, start, inspect, rm).
const DefaultCallTimeout = time.Minute

// timeout is the limit of a usual call.
func (c Client) timeout() time.Duration {
	if c.CallTimeout == 0 {
		return DefaultCallTimeout
	}
	return c.CallTimeout
}

// NewClient returns a Client that runs the podman of PATH.
func NewClient() Client { return Client{Runner: ExecRunner{}} }

// call runs podman, for at most limit (0 is no limit), and returns its trimmed stdout. A non-zero exit is an error carrying podman's
// own message, which wraps ErrNotFound when podman says it does not know the object.
func (c Client) call(ctx context.Context, limit time.Duration, args ...string) (string, error) {
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	out, err := c.Runner.Podman(ctx, args...)
	if err != nil {
		return "", err
	}
	if out.ExitCode != 0 {
		message := strings.TrimSpace(string(out.Stderr))
		if lower := strings.ToLower(message); strings.Contains(lower, "no such") || strings.Contains(lower, "not known") {
			return "", fmt.Errorf("podman %s: %w: %s", args[0], ErrNotFound, message)
		}
		return "", fmt.Errorf("podman %s: exit code %d: %s", args[0], out.ExitCode, message)
	}
	return strings.TrimSpace(string(out.Stdout)), nil
}

// Create makes a container from args (everything after `podman create`) and returns its full id.
func (c Client) Create(ctx context.Context, args []string) (string, error) {
	id, err := c.call(ctx, c.timeout(), append([]string{"create"}, args...)...)
	if err != nil {
		return "", err
	}
	if !fullID.MatchString(id) {
		return "", fmt.Errorf("podman create printed %q, not a container id", id)
	}
	return id, nil
}

// Init has the runtime create the container and its cgroup without starting its process.
func (c Client) Init(ctx context.Context, id string) error {
	return c.byID(ctx, c.timeout(), "init", id)
}

// Start starts a created or initialized container.
func (c Client) Start(ctx context.Context, id string) error {
	return c.byID(ctx, c.timeout(), "start", id)
}

// Stop stops the container, SIGKILL after grace seconds.
func (c Client) Stop(ctx context.Context, id string, grace int) error {
	return c.byID(ctx, time.Duration(grace)*time.Second+c.timeout()/2, "stop", id, "--time", fmt.Sprint(grace))
}

// Remove removes the container by its full id; one that is already gone is fine.
func (c Client) Remove(ctx context.Context, id string) error {
	err := c.byID(ctx, c.timeout(), "rm", id, "--force", "--time", "0")
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Wait blocks until the container has stopped and returns its exit code.
func (c Client) Wait(ctx context.Context, id string) (int, error) {
	if !fullID.MatchString(id) {
		return 0, fmt.Errorf("refusing to wait for %q: not a full container id", id)
	}
	text, err := c.call(ctx, 0, "wait", id)
	if err != nil {
		return 0, err
	}
	var code int
	if _, err := fmt.Sscanf(text, "%d", &code); err != nil {
		return 0, fmt.Errorf("podman wait printed %q", text)
	}
	return code, nil
}

func (c Client) byID(ctx context.Context, limit time.Duration, verb, id string, options ...string) error {
	if !fullID.MatchString(id) {
		return fmt.Errorf("refusing to %s %q: not a full container id", verb, id)
	}
	_, err := c.call(ctx, limit, append([]string{verb}, append(options, id)...)...)
	return err
}

// Container is what `podman container inspect` says about one container.
type Container struct {
	ID    string
	Name  string
	Image string
	// Status is podman's word: created, initialized, running, stopped, exited, ...
	Status     string
	Pid        int
	ExitCode   int
	OOMKilled  bool
	StartedAt  time.Time
	FinishedAt time.Time
	Labels     map[string]string
}

// Ran reports whether the container's process was ever started.
func (c Container) Ran() bool { return !c.StartedAt.IsZero() && c.StartedAt.Year() > 1 }

// Stopped reports whether the container has a terminal status: its process is gone and will not
// come back, so nothing of it can still write to the workspace.
func (c Container) Stopped() bool { return c.Status == "exited" || c.Status == "stopped" }

// inspectJSON is the part of `podman container inspect` the harness reads.
type inspectJSON struct {
	ID    string `json:"Id"`
	Name  string
	Image string
	State struct {
		Status     string
		Pid        int
		ExitCode   int
		OOMKilled  bool
		StartedAt  time.Time
		FinishedAt time.Time
	}
	Config struct{ Labels map[string]string }
}

// Inspect describes the container with this id or name; a missing one is ErrNotFound.
func (c Client) Inspect(ctx context.Context, idOrName string) (Container, error) {
	text, err := c.call(ctx, c.timeout(), "container", "inspect", "--format", "json", idOrName)
	if err != nil {
		return Container{}, err
	}
	var found []inspectJSON
	if err := json.Unmarshal([]byte(text), &found); err != nil {
		return Container{}, fmt.Errorf("read podman inspect output: %w", err)
	}
	if len(found) != 1 {
		return Container{}, fmt.Errorf("podman inspect %s: %d results, want 1: %w", idOrName, len(found), ErrNotFound)
	}
	f := found[0]
	return Container{
		ID: f.ID, Name: strings.TrimPrefix(f.Name, "/"), Image: f.Image, Status: f.State.Status, Pid: f.State.Pid,
		ExitCode: f.State.ExitCode, OOMKilled: f.State.OOMKilled, StartedAt: f.State.StartedAt, FinishedAt: f.State.FinishedAt,
		Labels: f.Config.Labels,
	}, nil
}

// ImageID resolves an image reference to its full id; a missing image is ErrNotFound.
func (c Client) ImageID(ctx context.Context, ref string) (string, error) {
	id, err := c.call(ctx, c.timeout(), "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		return "", err
	}
	id = strings.TrimPrefix(id, "sha256:")
	if !fullID.MatchString(id) {
		return "", fmt.Errorf("podman image inspect printed %q for %s, not an image id", id, ref)
	}
	return id, nil
}
