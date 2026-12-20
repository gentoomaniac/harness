package sandbox

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// repoName is what is left of a folder name once it is usable in an image name.
var notRepoChar = regexp.MustCompile(`[^a-z0-9]+`)

// ProjectImageRepo is the repository `harness sandbox build` gives the image of a project's
// Containerfile: localhost/harness-<name of the workspace folder>.
func ProjectImageRepo(workspaceRoot string) string {
	name := strings.Trim(notRepoChar.ReplaceAllString(strings.ToLower(filepath.Base(workspaceRoot)), "-"), "-")
	if name == "" {
		name = "project"
	}
	return "localhost/harness-" + name
}

// imageRef is the shape of an image reference podman accepts: it starts with a letter or digit
// (never with `-`, which podman would read as an option), has no space, and may end in a digest.
var imageRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:-]*(@sha256:[0-9a-f]{64})?$`)

// CheckImageRef refuses what is not an image reference.
func CheckImageRef(ref string) error {
	if !imageRef.MatchString(ref) || strings.Contains(ref, "..") {
		return fmt.Errorf("%q is not an image reference", ref)
	}
	return nil
}

// CheckDevice refuses a device path that is not clean, is not below /dev, or has a `:` (which
// podman reads as the start of the container path and the permissions).
func CheckDevice(device string) error {
	if filepath.Clean(device) != device || !strings.HasPrefix(device, "/dev/") || strings.ContainsAny(device, ":,") {
		return fmt.Errorf("%q must be a clean path below /dev without a colon or a comma", device)
	}
	return nil
}
