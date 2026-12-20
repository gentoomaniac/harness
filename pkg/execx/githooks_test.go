package execx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestGitIgnoresRepositoryHooksAndMonitor runs the real git in a repository whose config names
// a hooks folder and a fsmonitor program: neither may run.
func TestGitIgnoresRepositoryHooksAndMonitor(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	hooks := filepath.Join(dir, "hooks")
	if err := os.Mkdir(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ntouch " + marker + "\n"
	for _, name := range []string{"pre-commit", "fsmonitor"} {
		if err := os.WriteFile(filepath.Join(hooks, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "core.hooksPath", hooks},
		{"config", "core.fsmonitor", filepath.Join(hooks, "fsmonitor")},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	identity := []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
	for _, argv := range [][]string{
		{"git", "commit", "-q", "--allow-empty", "-m", "x"},
		{"git", "status"},
	} {
		result, err := Run(context.Background(), Spec{Argv: argv, Dir: dir, Env: identity})
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("%v: %v, exit %d: %s", argv, err, result.ExitCode, result.Output)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a hook or the fsmonitor of the repository ran")
	}
}
