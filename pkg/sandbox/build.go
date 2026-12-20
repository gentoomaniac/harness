package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// ContentTag is the short hash of a Containerfile's content that names an image built from it.
func ContentTag(containerfile []byte) string {
	sum := sha256.Sum256(containerfile)
	return hex.EncodeToString(sum[:])[:12]
}

// Build builds the Containerfile at path with contextDir as the build context and tags the
// image repo:<content tag> and repo:latest. It returns what podman printed.
func (c Client) Build(ctx context.Context, repo, containerfilePath, contextDir string, content []byte) (string, error) {
	out, err := c.Runner.Podman(ctx, "build", "-t", repo+":"+ContentTag(content), "-t", repo+":latest", "-f", containerfilePath, contextDir)
	printed := strings.TrimSpace(string(out.Stdout) + string(out.Stderr))
	if err != nil {
		return printed, err
	}
	if out.ExitCode != 0 {
		return printed, fmt.Errorf("podman build: exit code %d", out.ExitCode)
	}
	return printed, nil
}

// Info is what `harness sandbox check` reads from `podman info`.
type Info struct {
	Version         string
	Rootless        bool
	CgroupVersion   string
	Controllers     []string
	PastaExecutable string
}

// Info asks podman about itself. The field that may be empty (pasta) is not the last, since
// the client trims trailing whitespace.
func (c Client) Info(ctx context.Context) (Info, error) {
	text, err := c.call(ctx, c.timeout(), "info", "--format", "{{.Version.Version}}\t{{.Host.Security.Rootless}}\t{{.Host.CgroupsVersion}}\t{{.Host.Pasta.Executable}}\t{{.Host.CgroupControllers}}")
	if err != nil {
		return Info{}, err
	}
	fields := strings.Split(text, "\t")
	if len(fields) != 5 {
		return Info{}, fmt.Errorf("podman info printed %q", text)
	}
	return Info{
		Version: fields[0], Rootless: fields[1] == "true", CgroupVersion: fields[2],
		PastaExecutable: fields[3], Controllers: strings.Fields(strings.Trim(fields[4], "[]")),
	}, nil
}
