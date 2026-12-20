package execx

// The tables below are the built-in denies of design.md §7. They win over the allowlist: a
// harness.toml that allows `rm` still cannot run it. Programs are matched by the basename of
// argv[0], so /bin/rm and ./rm count as rm.

// deniedPrograms maps each always-denied program to the reason given in the error.
var deniedPrograms = denyTable(map[string][]string{
	"shell or launcher (could run anything the allowlist does not name)": {
		"sh", "bash", "zsh", "dash", "fish", "ksh", "csh", "tcsh", "busybox", "env", "xargs", "nohup",
		"setsid", "timeout", "nice", "ionice", "exec", "eval", "command", "builtin", "time", "chroot",
		"unshare", "nsenter", "stdbuf", "flock", "script", "watch", "parallel",
	},
	"interpreter or debugger (could run anything)": {
		"perl", "python", "python3", "ruby", "node", "lua", "awk", "gawk", "gdb", "strace", "ltrace",
	},
	"can delete or overwrite any file": {"find", "tee", "dd"},
	"privilege escalation":             {"sudo", "su", "doas", "pkexec"},
	"deleting files":                   {"rm", "rmdir", "shred", "unlink"},
	"network access": {
		"curl", "wget", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "socat", "telnet", "ftp",
	},
	"package manager or installer (the harness never installs software)": {
		"emerge", "apt", "apt-get", "dnf", "yum", "pacman", "pip", "pip3", "npm", "npx", "yarn", "pnpm",
		"cargo", "gem", "brew", "flatpak", "snap",
	},
	"container runtime": {"podman", "docker"},
})

// deniedGitGlobalOptions are git options before the subcommand that redirect git's config,
// code or repository. They are denied in every spelling (`-c`, `--git-dir=x`, `--git-dir x`).
var deniedGitGlobalOptions = []string{
	"-c", "--config-env", "--exec-path", "--git-dir", "--work-tree", "--namespace",
}

// harmlessGitGlobalOptions are the git options before the subcommand that take no argument
// and change nothing important. Any other option there is refused, because an unknown option
// may take an argument and hide where the subcommand starts.
var harmlessGitGlobalOptions = map[string]bool{
	"--no-pager": true, "-p": true, "--paginate": true, "-P": true,
	"--no-optional-locks": true, "--no-lazy-fetch": true, "--no-replace-objects": true,
	"--literal-pathspecs": true, "--glob-pathspecs": true, "--noglob-pathspecs": true,
	"--icase-pathspecs": true,
}

// allowedGitSubcommands are the read-only subcommands; every other one is denied, so a new
// or unknown subcommand (or an alias) is never run by accident. Committing is a step kind of
// its own, not something a command may do.
var allowedGitSubcommands = toSet([]string{
	"status", "log", "diff", "show", "rev-parse", "describe", "ls-files", "blame", "grep",
	"shortlog", "cat-file",
})

// deniedGitLongOptions are options of the read-only subcommands that write files or run
// helper programs. Git accepts any unambiguous abbreviation of a long option, so an argument
// is denied when its name is a prefix of one of these (at least `--x`) or starts with --output.
var deniedGitLongOptions = []string{
	"--output", "--ext-diff", "--textconv", "--open-files-in-pager",
}

// deniedGitShortOption is `git grep -O[pager]`, which runs a program. It is looked for
// anywhere in a single-dash argument of grep, to catch clusters such as -nO.
const deniedGitShortOption = "O"

// gitEnv makes git ignore user and system config, never ask for credentials, never page, never
// fetch lazily and never run an external diff. core.hooksPath and core.fsmonitor are set
// through GIT_CONFIG_COUNT, which outranks the repository's config, so no hook or monitor the
// repository names runs on the host. The rest of the repository's own .git/config stays in
// effect: the project is trusted (design.md section 7).
var gitEnv = []string{
	"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1",
	"GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat",
	"GIT_CONFIG_COUNT=2",
	"GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0=/dev/null",
	"GIT_CONFIG_KEY_1=core.fsmonitor", "GIT_CONFIG_VALUE_1=false",
}

// gitEnvUnset are variables removed from the inherited environment for git.
var gitEnvUnset = []string{"GIT_EXTERNAL_DIFF"}

func denyTable(reasonToPrograms map[string][]string) map[string]string {
	programToReason := map[string]string{}
	for reason, programs := range reasonToPrograms {
		for _, program := range programs {
			programToReason[program] = reason
		}
	}
	return programToReason
}

func toSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}
