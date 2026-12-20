package sandbox

import (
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
