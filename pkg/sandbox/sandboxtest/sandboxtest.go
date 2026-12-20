// Package sandboxtest helps tests that need a real rootless podman: it finds podman, builds a
// tiny test image from an image that is already present locally (nothing is ever pulled) and
// removes the containers a test made, by the ids it recorded.
package sandboxtest

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/sandbox"
)

//go:embed Containerfile
var containerfile []byte

// TestLabel is put on every container a test creates; `podman ps -a --filter label=harness.test=1`
// must be empty after a run of the tests.
const TestLabel = "harness.test=1"

// baseCandidates are the local images the test image can be built on, in order of preference.
var baseCandidates = []string{
	"docker.io/library/alpine:3.22", "docker.io/library/alpine:latest", "docker.io/library/busybox:latest",
}

var (
	buildOnce sync.Once
	image     string
	skipWhy   string
)

// Require skips the test unless a rootless podman works and a base image is present locally,
// and returns the test image's reference (localhost/harness-test:<hash>) and its id.
func Require(t *testing.T) (ref, id string) {
	t.Helper()
	buildOnce.Do(func() { image, skipWhy = buildImage() })
	if skipWhy != "" {
		t.Skip(skipWhy)
	}
	id, err := sandbox.NewClient().ImageID(context.Background(), image)
	if err != nil {
		t.Fatal(err)
	}
	return image, id
}

// Derived builds an image on top of the test image with extra Containerfile lines (an
// ENTRYPOINT, say) and returns its reference and id. It builds with --pull=never.
func Derived(t *testing.T, lines string) (ref, id string) {
	t.Helper()
	base, _ := Require(t)
	content := []byte("FROM " + base + "\n" + lines + "\n")
	sum := sha256.Sum256(content)
	ref = "localhost/harness-test-derived:" + hex.EncodeToString(sum[:])[:12]
	client := sandbox.NewClient()
	if id, err := client.ImageID(context.Background(), ref); err == nil {
		return ref, id
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(cache, "local-harness-work")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(scratch, "sandboxtest")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "Containerfile")
	if err := os.WriteFile(file, content, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "podman", "build", "--pull=never", "-t", ref, "-f", file, dir).CombinedOutput(); err != nil {
		t.Fatalf("build the derived test image: %v: %s", err, out)
	}
	if id, err = client.ImageID(ctx, ref); err != nil {
		t.Fatal(err)
	}
	return ref, id
}

func buildImage() (ref, skip string) {
	podman, err := exec.LookPath("podman")
	if err != nil {
		return "", "podman is not installed"
	}
	client := sandbox.NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var base, baseID string
	for _, candidate := range baseCandidates {
		if baseID, err = client.ImageID(ctx, candidate); err == nil {
			base = candidate
			break
		}
	}
	if base == "" {
		return "", "no base image is present locally (looked for " + strings.Join(baseCandidates, ", ") + "); tests never pull"
	}
	sum := sha256.Sum256(append(append([]byte{}, containerfile...), baseID...))
	ref = "localhost/harness-test:" + hex.EncodeToString(sum[:])[:12]
	if _, err := client.ImageID(ctx, ref); err == nil {
		return ref, ""
	}
	// The build folder is tiny; it still stays out of /tmp, which is a tmpfs here.
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", "no cache folder for the build context: " + err.Error()
	}
	scratch := filepath.Join(cache, "local-harness-work")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return "", err.Error()
	}
	dir, err := os.MkdirTemp(scratch, "sandboxtest")
	if err != nil {
		return "", "cannot make a build folder: " + err.Error()
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "Containerfile")
	if err := os.WriteFile(file, containerfile, 0o644); err != nil {
		return "", err.Error()
	}
	build := exec.CommandContext(ctx, podman, "build", "--pull=never", "--build-arg", "BASE="+base, "-t", ref, "-f", file, dir)
	if out, err := build.CombinedOutput(); err != nil {
		return "", "the test image could not be built from " + base + ": " + err.Error() + ": " + string(out)
	}
	return ref, ""
}

// RemoveOnCleanup removes the container with this full id when the test ends, whatever state
// it is in. Call it with every id a test records.
func RemoveOnCleanup(t *testing.T, id string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := sandbox.NewClient().Remove(ctx, id); err != nil {
			t.Errorf("remove test container %s: %v", id, err)
		}
	})
}
