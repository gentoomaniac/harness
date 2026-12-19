package execx

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplit(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    []string
		wantErr string // part of the expected error; empty means success
	}{
		{name: "words", in: "make  check\tall", want: []string{"make", "check", "all"}},
		{name: "single quotes literal", in: `echo 'a "b" \n $x'`, want: []string{"echo", `a "b" \n $x`}},
		{name: "double quotes", in: `echo "a b" c`, want: []string{"echo", "a b", "c"}},
		{name: "double quote escapes", in: `echo "say \"hi\" \\ \n"`, want: []string{"echo", `say "hi" \ \n`}},
		{name: "quotes inside word", in: `--name="a b"`, want: []string{"--name=a b"}},
		{name: "empty quoted word", in: `x '' y`, want: []string{"x", "", "y"}},
		{name: "forbidden chars inside quotes are literal", in: `grep '|;&<>$*?()~' "a|b"`, want: []string{"grep", "|;&<>$*?()~", "a|b"}},
		{name: "tilde inside word", in: "a~b", want: []string{"a~b"}},
		{name: "pipe", in: "a | b", wantErr: `"|"`},
		{name: "semicolon", in: "a; b", wantErr: `";"`},
		{name: "ampersand", in: "a & b", wantErr: `"&"`},
		{name: "less", in: "a < b", wantErr: `"<"`},
		{name: "greater", in: "a > b", wantErr: `">"`},
		{name: "dollar", in: "echo $HOME", wantErr: `"$"`},
		{name: "backtick", in: "echo `id`", wantErr: "`"},
		{name: "newline", in: "a\nb", wantErr: "newline"},
		{name: "open paren", in: "(a)", wantErr: `"("`},
		{name: "close paren", in: "a)", wantErr: `")"`},
		{name: "star", in: "ls *.go", wantErr: `"*"`},
		{name: "question", in: "ls a?", wantErr: `"?"`},
		{name: "backslash", in: `a\ b`, wantErr: `"\\"`},
		{name: "tilde at word start", in: "ls ~/x", wantErr: "~"},
		{name: "unterminated single", in: "echo 'a", wantErr: "unterminated"},
		{name: "unterminated double", in: `echo "a\"`, wantErr: "unterminated"},
		{name: "empty", in: "", wantErr: "empty"},
		{name: "blank", in: " \t ", wantErr: "empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Split(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Split(%q) = %q, %v; want error containing %q", tt.in, got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Split(%q): %v", tt.in, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Split(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNewPolicyErrors(t *testing.T) {
	tests := []struct {
		name  string
		allow [][]string
	}{
		{name: "empty pattern", allow: [][]string{{}}},
		{name: "bad regex", allow: [][]string{{"make", "re:("}}},
		{name: "star not last", allow: [][]string{{"git", "*", "status"}}},
		{name: "star alone", allow: [][]string{{"*"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewPolicy(tt.allow); err == nil {
				t.Error("want error")
			}
		})
	}
}

func TestPolicyCheck(t *testing.T) {
	allow := [][]string{
		{"make", "check"},
		{"scripts/creature", "re:[a-z0-9_]+", "*"},
		{"git", "status", "--short"},
		{"git", "log", "*"},
		{"git", "-C", "re:.*", "status"},
		{"git", "push", "*"},
		{"rm", "*"},
		{"/bin/rm", "*"},
		{"./rm", "*"},
		{"sh", "-c", "*"},
		{"git", "-c", "*"},
		{"git", "--git-dir=x", "status"},
		{"git", "--git-dir", "x", "status"},
		{"git", "-cfoo=bar", "status"},
		{"git", "--bogus", "status"},
		{"git", "--no-pager", "commit", "*"},
		{"git", "-C", "x", "-C", "y", "reset", "*"},
		{"echo", "*"},
		{"ls", "re:-l|-a"},
	}
	policy, err := NewPolicy(allow)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		argv    []string
		wantErr string // part of the expected error; empty means allowed
	}{
		{name: "literal", argv: []string{"make", "check"}},
		{name: "literal too long", argv: []string{"make", "check", "x"}, wantErr: "not in the allowlist"},
		{name: "literal too short", argv: []string{"make"}, wantErr: "not in the allowlist"},
		{name: "literal differs", argv: []string{"make", "build"}, wantErr: "not in the allowlist"},
		{name: "regex and star", argv: []string{"scripts/creature", "imp_1", "--fast", "x"}},
		{name: "regex and star, no extra", argv: []string{"scripts/creature", "imp_1"}},
		{name: "regex mismatch", argv: []string{"scripts/creature", "Imp"}, wantErr: "not in the allowlist"},
		{name: "regex is anchored", argv: []string{"scripts/creature", "imp 1"}, wantErr: "not in the allowlist"},
		{name: "regex alternation anchored", argv: []string{"ls", "-lx"}, wantErr: "not in the allowlist"},
		{name: "regex alternation", argv: []string{"ls", "-a"}},
		{name: "star needs the command itself", argv: []string{}, wantErr: "empty"},
		{name: "not listed", argv: []string{"cat", "x"}, wantErr: "not in the allowlist"},
		{name: "git status", argv: []string{"git", "status", "--short"}},
		{name: "git log", argv: []string{"git", "log", "-3"}},
		{name: "git -C allowed", argv: []string{"git", "-C", "dir", "status"}},

		{name: "deny rm", argv: []string{"rm", "-rf", "x"}, wantErr: "always denied"},
		{name: "deny /bin/rm", argv: []string{"/bin/rm", "x"}, wantErr: "always denied"},
		{name: "deny ./rm", argv: []string{"./rm", "x"}, wantErr: "always denied"},
		{name: "deny shell", argv: []string{"sh", "-c", "x"}, wantErr: "always denied"},
		{name: "deny launcher", argv: []string{"/usr/bin/env", "make"}, wantErr: "always denied"},
		{name: "git push", argv: []string{"git", "push", "origin"}, wantErr: "git push is always denied"},
		{name: "git -C x push", argv: []string{"git", "-C", "x", "push"}, wantErr: "git push is always denied"},
		{name: "git -c a=b status", argv: []string{"git", "-c", "a=b", "status"}, wantErr: "-c is always denied"},
		{name: "git -c first", argv: []string{"git", "-c", "x"}, wantErr: "-c is always denied"},
		{name: "git -cfoo=bar", argv: []string{"git", "-cfoo=bar", "status"}, wantErr: "always denied"},
		{name: "git --git-dir=x", argv: []string{"git", "--git-dir=x", "status"}, wantErr: "always denied"},
		{name: "git --git-dir x", argv: []string{"git", "--git-dir", "x", "status"}, wantErr: "always denied"},
		{name: "git unknown global option", argv: []string{"git", "--bogus", "status"}, wantErr: "not supported"},
		{name: "git denied after harmless option", argv: []string{"git", "--no-pager", "commit", "-m", "x"}, wantErr: "git commit is always denied"},
		{name: "git denied after two -C", argv: []string{"git", "-C", "x", "-C", "y", "reset", "--hard"}, wantErr: "git reset is always denied"},
		{name: "git -C value looks like subcommand", argv: []string{"git", "-C", "push", "status"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := policy.Check(tt.argv)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Check(%q): %v", tt.argv, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Check(%q) = %v; want error containing %q", tt.argv, err, tt.wantErr)
			}
		})
	}
}

func TestPolicyDeniesEveryFamily(t *testing.T) {
	// A pattern for every denied program, to show that no allowlist entry lifts a deny.
	var allow [][]string
	for program := range deniedPrograms {
		allow = append(allow, []string{program, "*"})
	}
	policy, err := NewPolicy(allow)
	if err != nil {
		t.Fatal(err)
	}
	for program := range deniedPrograms {
		if err := policy.Check([]string{program, "x"}); err == nil {
			t.Errorf("%s: want denied", program)
		}
	}
	for _, subcommand := range []string{
		"push", "add", "commit", "remote", "config", "credential", "daemon", "send-email", "fetch", "pull",
		"clone", "submodule", "filter-branch", "gc", "clean", "reset", "checkout", "switch", "restore", "rm",
		"update-ref", "stash", "rebase", "merge", "apply", "am", "init", "tag", "branch", "some-alias",
	} {
		if err := (&Policy{}).Check([]string{"git", subcommand}); err == nil || !strings.Contains(err.Error(), "always denied") {
			t.Errorf("git %s: want always denied, got %v", subcommand, err)
		}
	}
	for _, option := range deniedGitGlobalOptions {
		if err := (&Policy{}).Check([]string{"git", option, "x", "status"}); err == nil || !strings.Contains(err.Error(), "always denied") {
			t.Errorf("git %s: want always denied, got %v", option, err)
		}
	}
}

func TestPolicyDeniesByFamily(t *testing.T) {
	families := map[string][]string{
		"launchers":    {"busybox", "ksh", "csh", "tcsh", "command", "builtin", "time", "ionice", "chroot", "unshare", "nsenter", "stdbuf", "flock", "script", "watch", "parallel", "nohup", "xargs"},
		"interpreters": {"perl", "python", "python3", "ruby", "node", "lua", "awk", "gawk", "gdb", "strace", "ltrace"},
		"writers":      {"find", "tee", "dd"},
		"privilege":    {"sudo", "su", "doas", "pkexec"},
		"deleting":     {"rm", "rmdir", "shred", "unlink"},
		"network":      {"curl", "wget", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "socat", "telnet", "ftp"},
		"installers":   {"emerge", "apt", "apt-get", "dnf", "yum", "pacman", "pip", "pip3", "npm", "npx", "yarn", "pnpm", "cargo", "gem", "brew", "flatpak", "snap"},
		"containers":   {"podman", "docker"},
	}
	// Every program is allowlisted with a bare "*" pattern per name, to show the deny wins.
	var allow [][]string
	for _, programs := range families {
		for _, program := range programs {
			allow = append(allow, []string{program, "*"}, []string{"/usr/bin/" + program, "*"})
		}
	}
	policy, err := NewPolicy(allow)
	if err != nil {
		t.Fatal(err)
	}
	for family, programs := range families {
		for _, program := range programs {
			for _, argv0 := range []string{program, "/usr/bin/" + program, "./" + program} {
				if err := policy.Check([]string{argv0, "x"}); err == nil || !strings.Contains(err.Error(), "always denied") {
					t.Errorf("%s: %s: want always denied, got %v", family, argv0, err)
				}
			}
		}
	}
}

func TestPolicyGitReadOnly(t *testing.T) {
	policy, err := NewPolicy([][]string{{"git", "*"}})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		argv    []string
		wantErr string // part of the expected error; empty means allowed
	}{
		{name: "status", argv: []string{"git", "status"}},
		{name: "log", argv: []string{"git", "log", "--oneline", "-3"}},
		{name: "diff stat", argv: []string{"git", "diff", "--stat", "HEAD~1", "--", "a.go"}},
		{name: "grep", argv: []string{"git", "grep", "-n", "foo"}},
		{name: "pickaxe with capital O", argv: []string{"git", "log", "-SOpus"}},
		{name: "path after --", argv: []string{"git", "log", "--", "a.go"}},
		{name: "no-ext-diff", argv: []string{"git", "diff", "--no-ext-diff"}},
		{name: "-C then read-only", argv: []string{"git", "-C", "x", "show", "HEAD"}},
		{name: "denied option after --", argv: []string{"git", "log", "--", "--output=x"}, wantErr: "always denied"},
		{name: "denied option after -- operand", argv: []string{"git", "log", "--format=--", "--output=x"}, wantErr: "always denied"},
		{name: "denied option after separate --", argv: []string{"git", "diff", "--", "a", "--ext-diff"}, wantErr: "always denied"},
		{name: "output", argv: []string{"git", "log", "--output=file"}, wantErr: "--output=file is always denied"},
		{name: "output separate", argv: []string{"git", "diff", "--output", "file"}, wantErr: "always denied"},
		{name: "output abbreviation", argv: []string{"git", "diff", "--outp=file"}, wantErr: "always denied"},
		{name: "output indicator", argv: []string{"git", "diff", "--output-indicator-new=x"}, wantErr: "always denied"},
		{name: "ext-diff", argv: []string{"git", "diff", "--ext-diff"}, wantErr: "always denied"},
		{name: "ext-diff abbreviation", argv: []string{"git", "diff", "--ext"}, wantErr: "always denied"},
		{name: "textconv", argv: []string{"git", "show", "--textconv", "HEAD:x"}, wantErr: "always denied"},
		{name: "cat-file textconv", argv: []string{"git", "cat-file", "--textconv", "HEAD:x"}, wantErr: "always denied"},
		{name: "open-files-in-pager", argv: []string{"git", "grep", "--open-files-in-pager=sh", "x"}, wantErr: "always denied"},
		{name: "grep -O", argv: []string{"git", "grep", "-O", "x"}, wantErr: "always denied"},
		{name: "grep -Opager", argv: []string{"git", "grep", "-Osh", "x"}, wantErr: "always denied"},
		{name: "grep cluster", argv: []string{"git", "grep", "-nO", "x"}, wantErr: "always denied"},
		{name: "branch", argv: []string{"git", "branch", "-D", "x"}, wantErr: "only read-only"},
		{name: "stash", argv: []string{"git", "stash"}, wantErr: "only read-only"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := policy.Check(tt.argv)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Check(%q): %v", tt.argv, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Check(%q) = %v; want error containing %q", tt.argv, err, tt.wantErr)
			}
		})
	}
}
