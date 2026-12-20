package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func testPlan() Plan {
	return Plan{
		Name: "harness-o-step-1", Owner: "o", WorkspaceHash: "w", ExtraLabels: []string{"harness.test=1"},
		ImageID: strings.Repeat("a", 64), Workspace: "/work/ws", WorkDir: "/work/ws/sub",
		ReadOnly: []string{"/work/ws/.git", "/work/ws/harness.toml"}, HiddenDirs: []string{"/work/ws/harness"}, HiddenFiles: []string{"/work/ws/secret"},
		Mounts: []string{"/opt/toolchain"}, Network: "none",
		Limits: Limits{MemoryBytes: 1 << 30, Pids: 100, CPUs: 1.5}, TmpMax: 64 << 20,
		LogPath: "/run/outputs/step-1.log", Argv: []string{"make", "-j", "4"},
	}
}

// pairs returns the values of each flag in args; a flag without a value has "".
func pairs(args []string) map[string][]string {
	found := map[string][]string{}
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "--") {
			continue
		}
		flag, value := args[i], ""
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			value = args[i+1]
			i++
		}
		found[flag] = append(found[flag], value)
	}
	return found
}

func TestCreateArgsFlags(t *testing.T) {
	args, err := testPlan().CreateArgs()
	if err != nil {
		t.Fatal(err)
	}
	got := pairs(args)
	want := map[string]string{
		"--pull": "never", "--name": "harness-o-step-1", "--userns": "keep-id", "--cap-drop": "all", "--security-opt": "no-new-privileges",
		"--memory": "1073741824", "--memory-swap": "1073741824", "--pids-limit": "100", "--cpus": "1.5", "--network": "none",
		"--log-driver": "k8s-file", "--log-opt": "path=/run/outputs/step-1.log", "--workdir": "/work/ws/sub",
	}
	for flag, value := range want {
		if !slices.Contains(got[flag], value) {
			t.Errorf("%s %s is missing from %v", flag, value, args)
		}
	}
	if !slices.Contains(got["--entrypoint"], "") || !slices.Contains(args, "--http-proxy=false") {
		t.Errorf("the entrypoint is not cleared or the proxy variables are copied: %v", args)
	}
	for _, flag := range []string{"--init", "--read-only"} {
		if _, found := got[flag]; !found {
			t.Errorf("%s is missing", flag)
		}
	}
	for _, value := range []string{"/run", "/tmp:rw,exec,mode=1777,size=67108864"} {
		if !slices.Contains(got["--tmpfs"], value) {
			t.Errorf("--tmpfs %s is missing from %v", value, got["--tmpfs"])
		}
	}
	for _, env := range []string{"HOME=/tmp", "XDG_CACHE_HOME=/tmp", "TMPDIR=/tmp"} {
		if !slices.Contains(got["--env"], env) {
			t.Errorf("--env %s is missing", env)
		}
	}
	for _, label := range []string{"harness.owner=o", "harness.workspace=w", "harness.test=1"} {
		if !slices.Contains(got["--label"], label) {
			t.Errorf("label %s is missing", label)
		}
	}
	if _, found := got["--group-add"]; found {
		t.Error("--group-add keep-groups without devices")
	}
	if tail := args[len(args)-4:]; !slices.Equal(tail, []string{strings.Repeat("a", 64), "make", "-j", "4"}) {
		t.Errorf("the image id and the command are not last: %v", tail)
	}
}

func TestCreateArgsMounts(t *testing.T) {
	args, err := testPlan().CreateArgs()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"type=bind,source=/work/ws,destination=/work/ws",
		"type=bind,source=/work/ws/.git,destination=/work/ws/.git,ro=true",
		"type=bind,source=/work/ws/harness.toml,destination=/work/ws/harness.toml,ro=true",
		"type=bind,source=/opt/toolchain,destination=/opt/toolchain,ro=true",
		"type=tmpfs,destination=/work/ws/harness,ro=true,tmpfs-size=4k,notmpcopyup",
		"type=bind,source=/dev/null,destination=/work/ws/secret,ro=true",
	}
	if got := pairs(args)["--mount"]; !slices.Equal(got, want) {
		t.Errorf("mounts:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestCreateArgsDevicesAddGroups(t *testing.T) {
	plan := testPlan()
	plan.Devices, plan.Network = []string{"/dev/dri", "/dev/kfd"}, "pasta"
	args, err := plan.CreateArgs()
	if err != nil {
		t.Fatal(err)
	}
	got := pairs(args)
	if !slices.Equal(got["--device"], []string{"/dev/dri", "/dev/kfd"}) || !slices.Equal(got["--group-add"], []string{"keep-groups"}) || !slices.Contains(got["--network"], "pasta") {
		t.Errorf("devices, groups or network wrong: %v", args)
	}
}

func TestCreateArgsRefusePathsPodmanCannotCarry(t *testing.T) {
	for _, path := range []string{"/work/a,b", `/work/a"b`, "/work/a\nb"} {
		plan := testPlan()
		plan.ReadOnly = []string{path}
		if _, err := plan.CreateArgs(); err == nil {
			t.Errorf("a path %q was accepted", path)
		}
	}
}

func TestResolveDenied(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"keys", "keys-old", "plain"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	dirs, files, err := ResolveDenied(Tree{Root: root, Real: root}, []string{
		filepath.Join(root, "keys*"), filepath.Join(root, ".env"), filepath.Join(root, "missing"), outside,
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(dirs)
	if !slices.Equal(dirs, []string{filepath.Join(root, "keys"), filepath.Join(root, "keys-old")}) || !slices.Equal(files, []string{filepath.Join(root, ".env")}) {
		t.Errorf("dirs %v, files %v", dirs, files)
	}
}

func TestCheckLinks(t *testing.T) {
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	if err := os.WriteFile(one, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinks([]string{one, filepath.Join(dir, "missing")}); err != nil {
		t.Errorf("a file with one link: %v", err)
	}
	if err := os.Link(one, two); err != nil {
		t.Fatal(err)
	}
	if err := CheckLinks([]string{one}); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Errorf("a file with two links: %v", err)
	}
}

func TestFindGitDirs(t *testing.T) {
	root := t.TempDir()
	if dirs, err := FindGitDirs(root, 100); err != nil || dirs != nil {
		t.Errorf("no repository: %v, %v", dirs, err)
	}

	if err := os.MkdirAll(filepath.Join(root, ".git", "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if dirs, _ := FindGitDirs(root, 100); !slices.Equal(dirs, []string{filepath.Join(root, ".git")}) {
		t.Errorf("git dir: %v", dirs)
	}

	// A repository below the root is found too, one in a folder of a repository's .git is not looked for.
	nested := filepath.Join(root, "vendor", "lib", ".git")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	dirs, err := FindGitDirs(root, 100)
	if err != nil || !slices.Equal(dirs, []string{filepath.Join(root, ".git"), nested}) {
		t.Errorf("nested: %v, %v", dirs, err)
	}
	if _, err := FindGitDirs(root, 3); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("past the limit: %v", err)
	}

	// A worktree: .git is a file naming a git dir below the main repository's .git.
	tree := t.TempDir()
	main := filepath.Join(t.TempDir(), "main", ".git")
	gitDir := filepath.Join(main, "worktrees", "tree")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirs, err = FindGitDirs(tree, 100)
	if err != nil || !slices.Equal(dirs, []string{filepath.Join(tree, ".git"), gitDir, main}) {
		t.Errorf("worktree: %v, %v", dirs, err)
	}
	if got := (Repository{GitDir: gitDir, WorkTree: tree}).Dirs(); !slices.Equal(got, []string{gitDir, main}) {
		t.Errorf("Repository.Dirs = %v", got)
	}
	if got := (Repository{}).Dirs(); got != nil {
		t.Errorf("no repository: %v", got)
	}
}
