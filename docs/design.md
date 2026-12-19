# Design

How the harness is built and why. The requirements are in
[requirements.md](requirements.md) (R1-R22, acceptance tests §6);
this file is the inside. The same in diagrams: [architecture.md](architecture.md). Living
document: update it in the same commit as the change it describes. Decisions and what we
learned go into [learning-log.md](learning-log.md).

## 1. Idea in one paragraph

A small local model (gpt-oss:20b on a 16 GB card) is good at one short, well-framed decision
and bad at long, open-ended sessions: it takes shortcuts a status line offers, trusts its own
claims, stops mid-answer, polls badly and gets lost in long logs. So the **harness owns the
process**: it runs every command, waits for jobs, checks every result against the real output
and counts every limit. The model is called only for small judgement calls (triage after a
failure, an edit described in words, a short summary), each in a fresh conversation with only
what that call needs, and each call must end with a structured `finish_step` answer.

## 2. Generic core, project data outside

Nothing project-specific lives in the Go code. A project brings:

| What | Where | Documented in (planned) |
|---|---|---|
| Steps, commands, expected output | run sheet YAML (R1) | `docs/runsheet.md`, `examples/` |
| Allowed commands, workspace, model, limits, judge, MCP servers | `harness.toml` (R13) | `docs/config.md`, `examples/` |
| Fix lists from a judge | `fixes.json` (R9) | `docs/runsheet.md` |

If a feature only makes sense for one project, it becomes a field in the run sheet or the
config, not a code path (for example the packet's `SUMMARY.md` checks are `contains` patterns
on a file, not project code).

## 3. Packages

| Package | Job |
|---|---|
| `pkg/config` | load and validate `harness.toml`; defaults; `~` expansion |
| `pkg/runsheet` | run sheet and fix list types, YAML/JSON loading, validation, durations |
| `pkg/expect` | check a command result (`exit_code`, `last_line`, `output_empty`, `contains`, file checks) |
| `pkg/capout` | cap output to N lines and M bytes with a cut marker |
| `pkg/execx` | allowlisted command runner (argv, no shell), detached start (`setsid`), PID checks |
| `pkg/rundir` | the run folder (R10): `state.json` (atomic write), `events.jsonl`, outputs, model logs, incidents |
| `pkg/model` | chat client interface; Ollama native and OpenAI-compatible clients; a replay fake for tests |
| `pkg/agent` | one model call: prompt, tools, tool loop, nudges, `finish_step` validation (R2, R5-R7) |
| `pkg/tools` | built-in tools `read_excerpt`, `edit`, `finish_step` and their limits |
| `pkg/mcpclient` | connect to MCP servers from the config, expose allowlisted tools to `pkg/agent` (R16) |
| `pkg/engine` | the step engine: kinds, `on_fail`, retries, limits, escalation, resume (R1, R3, R4, R8, R9, R12) |
| `pkg/report` | `report.md` from `events.jsonl` (R11) |
| `pkg/mcpserver` | `harness mcp`: drive runs over MCP (R16) |
| `pkg/session` *(planned)* | interactive chat sessions: turn loop, permissions, compaction, session folder (R17) |
| `pkg/server` *(planned)* | `harness serve`: HTTP API, SSE event streams, token auth, embedded web UI (R18, R19) |
| `web/` *(planned)* | the web UI source (TypeScript); built into `pkg/server/dist` and embedded (R19) |
| `vscode/` *(planned)* | the VS Code / VSCodium extension (TypeScript), packaged as a `.vsix` (R20) |
| `pkg/lora` *(planned)* | dataset export, eval replays, adapter registry (R22) |
| `cmd/harness` | CLI (R14), Kong |

Dependencies point downwards: `cmd` → `engine`/`mcpserver` → `agent` → `model`/`tools`/`mcpclient`
→ `execx`/`rundir`/`expect`/`capout` → `config`/`runsheet`. Libraries: Kong (CLI), zerolog (logs),
`gopkg.in/yaml.v3`, `github.com/BurntSushi/toml`, `github.com/modelcontextprotocol/go-sdk`.

## 4. Run sheet (R1)

```yaml
name: nightly-full-run
vars: {target: site}                # ${target} in commands and patterns
steps:
  - id: tests
    title: Unit tests
    kind: command
    command: make check
    expect: {last_line: '^OK$'}
    on_fail: escalate
  - id: full-run
    kind: long_command
    command: scripts/runner ${target} all --full
    status: scripts/runner ${target} status
    status_id: '^STATUS run=(\S+)'   # optional: the job's id in the status line
    fresh: true                      # done only for an id not seen before the start (F1, F2)
    done: '^STATUS run=\S+ mode=full 11/11 ok; next: done$'
    fail: ['^STATUS run=\S+ STALE', '^\S+ +FAIL']
    poll: 5m
    timeout: 3h
    on_fail: escalate
```

Common step fields: `id`, `title`, `kind`, `on_fail` (`stop`|`retry`|`escalate`, default
`stop`), `retries` (0), `timeout` (default 10m for `command`, 3h for `long_command`;
`long_command` also has `poll`, default 5m, and `settle`, default 1m),
`model_tools` (allowlist of MCP tools for model calls in this step), `known_fixes`
(`{<fix_id>: [steps]}`, what a triage `fix` may pick, §5).

| Kind | Fields | Model |
|---|---|---|
| `command` | `command`, `expect` | triage on failure |
| `long_command` | `command`, `status`, `done`, `fail`, `status_id`, `fresh`, `poll`, `expect` | triage on failure |
| `edit` | `file`, `old`, `new`, `verify` (a command with `expect`) | no |
| `edit_from_words` | `instruction`, `files` (readable/editable), `anchor`, `verify` | yes |
| `commit` | `files`, `message` | no |
| `report` | `summary: true` for a model summary | optional |
| `judge` | `packet` (command + `expect`), `checks` (file `contains` patterns), `round` | no (cloud) |
| `apply_fixes` | `fixes` (path to `fixes.json`), `commit_message`, `then` (follow-up sheet) | for `edit_from_words` entries |

`expect` (all given checks must pass): `exit_code` (default 0), `last_line` (regex),
`output_empty`, `contains` (regex or list), `not_contains` (regex or list), and
`files: [{path, contains: [...], not_contains: [...]}]`.

Details fixed in `pkg/expect` and `pkg/capout`:
- `contains` and `not_contains` (also inside `files`) are matched **per line** (`(?m)`), so
  `^\S+ +FAIL` finds a FAIL line anywhere. `last_line` is matched against the last non-blank
  line, trailing whitespace removed. `output_empty` means only whitespace.
- File paths in `files` are relative to a base directory the caller gives and must stay inside
  it (`..` and absolute paths fail the check); the engine resolves them through `pathguard`
  instead (root and deny list), so a refused path fails the check with the reason.
- `Result.OutputFile` is the file with the **whole** output. `output_empty`, `contains` and
  `not_contains` then stream it line by line (a line over 16 MiB, or an unreadable file, fails
  the check: fail closed), so they see everything and not only the 8 MiB tail kept in memory.
  `last_line` and `capture` use the tail.
- `Check` lists **every** failed check, one short reason each, for the incident file. Patterns
  are compiled once by `Compile` when the sheet is loaded.
- Capped output (`capout.Cap`) keeps the **last** lines, cut at a line (or, for one huge line,
  UTF-8) boundary, behind a one-line marker `[cut N lines, M bytes at the start; the full output
  is in the run folder]`. The marker is not counted against the limits.

Details fixed in `pkg/runsheet`:
- One flat `Step` type serves all kinds; `fixes.json` is `{"steps": [...], "commit_message": ""}`
  with `edit` / `edit_from_words` steps in the same shape. Unknown fields are errors in both.
- `on_fail: retry` needs `retries > 0`. `capture` is allowed on `command` and `long_command`.
  `known_fixes` entries are `command` or `edit` steps and need no `id`. Step ids (1-64
  letters, digits, `_`, `-`) and the keys of `known_fixes` (`^[a-z0-9][a-z0-9_-]{0,63}$`) name
  files in the run folder, so they may not hold path characters.
- Load collects all problems (each names the step and the field) instead of stopping at the
  first. Unknown YAML fields are reported with a line number.
- `done` and `status_id` match the status output's last line; `fail` and `capture` match per
  line (`(?m)`). `status_id` and each `capture` regex need exactly one group.
- Variables: the engine calls `Step.Resolve(sheet.Vars, captured)` when it reaches a step.
  Resolve returns a copy with `${..}` replaced and the regexes compiled (`Step.Regexes()`). At
  load time the same check runs with a placeholder for captured values, so an unknown variable,
  or one captured only by a *later* step, is a load error. `$$` is a literal `$` (so a literal
  `${` is written `$${`); any other `$` (a regex anchor) is left alone.
- **Quoting:** values from `vars:` and `--var` are inserted as written everywhere, because the
  sheet author wrote them and may mean them as regex. **Captured** values come from program
  output, so in regex fields (`done`, `fail`, `status_id`, `capture`, and every `expect` regex
  including `verify`, `packet` and `checks`) they are inserted with `regexp.QuoteMeta`; in
  `command`, `file`, `old`, `new`, `message` and the like they stay plain.
- A field set on a kind that does not use it (`command` on an `edit`, `status` on a `command`)
  is a load error, also in `known_fixes` and `fixes.json` steps.
- `Fixes.Resolve` resolves all steps of a fix list up front, so a bad pattern is found before
  the first edit is applied.

**Strings:** `${var}` is replaced from `vars`, `--var k=v` and values captured by earlier steps
(`capture: {name: 'regex with one group'}` on any command step). A missing variable is a load
error, never an empty string.

## 5. Step engine (R3, R4, R8, R12)

```
for each step from state.current:
    record step_start
    result := run kind
    if expect passes                     -> step_end ok, next
    else if retries left and on_fail=retry -> retry
    else if triage allowed               -> one model call: retry | fix | escalate
                                            (a "done" answer counts as escalate, R7)
    else                                 -> escalate (incident file, stop or judge)
    write state.json (atomic: temp file + rename)
```

- **Success is only `expect`.** The model's words never mark a step done.
- **Commands** (`execx.Run`): no shell, stdin `/dev/null`, stdout and stderr on one pipe so
  their order is kept, teed to the run folder's log and to an in-memory tail (last 8 MiB, with
  a `Truncated` flag, and `TailStartsAtLine`: false when the cut fell inside a line, so its
  first line is partial and captures skip it). The child leads its own process group. On timeout or cancel the group
  gets SIGTERM, and SIGKILL after 5 s, so a grandchild that ignores SIGTERM does not outlive
  the step. On **every** end of the command the rest of its group is killed. To never signal a
  reused group ID, the leader is waited for with `waitid(WEXITED|WNOWAIT)`: it stays a zombie
  and keeps its PID (the group ID) until the group is killed, and only then is it reaped.
  Only a successful `waitid` leads to the group kill; if it fails (say a sandbox forbids it),
  the error is logged, the command is just waited for, the group is left alone (its ID might
  be reused by then) and the result says `GroupNotCleaned`. From then on timeouts and
  forwarded signals go to the leader alone, through `os.Process` (a pidfd on Linux), never to
  the group ID. Known limit: kernels without pidfds (before 5.4) leave a small race on the
  leader's PID in this fallback. Run reads the output through a
  pipe of its own: if a process outside the group still holds it 2 s after the command ended,
  the result says `Incomplete`, whatever the exit status. A command that cannot start (not found, not executable) is a step failure: exit
  code 127 with the error text as output, not an internal error.
- **Long jobs:** the harness starts its own binary as a tiny wrapper,
  `harness _job --exit-file outputs/<step>.exit -- <argv>`, with `setsid`, stdin `/dev/null`
  and stdout/stderr to `outputs/<step>-<attempt>.log`. The wrapper runs the command (no shell), and when
  it ends writes the exit code to the exit file (temp file + rename). So the exit code survives
  a harness that died meanwhile. The wrapper's PID and start time (from `/proc/<pid>/stat`, to
  rule out PID reuse) go into `state.json` at once (`execx.Job` is that plain record).
  - The wrapper is `harness _job --exit-file <path> -- <argv...>`, a hidden command. It runs
    the job as leader of its own process group and forwards SIGTERM, SIGINT and SIGHUP to that
    **group**; if the job is still there 10 s after the first signal, the group gets SIGKILL.
    When the job ends, what is left of its group is killed (same `WNOWAIT` rule as for
    commands), then the exit file is written: `128+signal` for a signalled job, `127` for one
    that could not start. Stopping a job: signal the wrapper.
  - **Launch handshake:** `--go-file <path> [--go-timeout <dur>]` makes the wrapper wait for
    that file (poll every 20 ms, default timeout 30 s) **before** it starts the command. If the
    file never appears it ends with code 125, a signal while waiting with `128+signal`; either
    way it starts nothing and writes no exit file. `execx.StartJob` takes `GoPath`/`GoTimeout`
    (the path must not exist yet), `execx.ReleaseJob` creates the file. The engine records the
    job between the two, so a crash in between can never leave a job running that no state
    knows (§5, `long_command`).
  - `LogPath` and `ExitPath` must be absolute, and **`ExitPath` must not exist**: the engine
    uses a fresh path per attempt (`<step>-<attempt>.exit`), so an old file can never pass for
    the result of this job.
    Two attempts could only share one not-yet-existing path if they ran at the same time, and
    they cannot: one harness process holds the run lock while it starts jobs.
  - **Failed start:** everything that can fail (the boot ID) is read before the wrapper starts.
    If reading the start time fails afterwards, the wrapper gets SIGTERM, so it stops the job's
    own process group, and is waited for (at most its kill grace plus 5 s, then SIGKILL).
  - **PID reuse:** `Alive` is true only if `kill(pid, 0)` succeeds, the process is not a
    zombie (`Z`), the kernel boot ID (`/proc/sys/kernel/random/boot_id`, stored in the `Job`)
    is the same, and field 22 of `/proc/<pid>/stat` (start time in clock ticks since boot)
    equals the recorded one. The stat line is parsed after its last `)`, because the command
    name in field 2 may contain spaces and parentheses.
  - `Job.Wait()` works only in the process that started the job; after a resume the job is
    polled with `Alive` and the exit file read with `ReadExit` (missing = still running or
    killed, garbage = error).
- **Waiting** is event-based: `Wait()` on the wrapper while this harness process started it;
  after a resume, a liveness check (`kill(pid, 0)` plus the start time) every few seconds. The
  `status` command runs every `poll` interval and once after the job ends. The model is never
  called while waiting.
- **Job outcome:** **done** = the `done` pattern on the status's last line (for a fresh id, see
  below) **and**, once the job has ended, `expect` on the job's own output and exit file.
  **Failed** = a `fail` pattern (for a fresh id), a job that ended without reaching `done`
  within `settle` (default 1m, for status files to catch up), a missing exit file after the
  job ended (killed), or `timeout`.
- **Fresh results (F1/F2, AT 1/2):** with `fresh: true` and `status_id` set:
  1. Before the start the harness runs `status` once and stores the id as the **baseline**.
     No match (for example `no run`) means the baseline is empty. `done`/`fail` patterns are
     **ignored** on this pre-start status: a `STALE` or `11/11 ok; next: done` there is only the
     state the new run replaces (AT 1, AT 2).
  2. After the start, a status whose id equals the baseline (or has no id) is "not started yet":
     neither done nor failed, only the timeout and job-ended rules apply.
  3. Only a status with a new id is checked against `fail` and `done`.
  4. If the job has ended and, after `settle`, the status id still equals the baseline, the
     step fails with reason `stale_or_not_fresh` and the incident says the runner may reuse ids
     (then `fresh` can't be used with it). Never a silent pass.
- **Escalation:** writes `incidents/<n>-<step>.md` (step, command, capped output, the model's
  notes), records an event, then either stops (exit code 3, `state=escalated`) or, with judge
  mode `call`, runs the judge.
- **Resume:** `harness resume <id>` loads `state.json`, re-attaches to a running job (or reads
  its exit file) or re-runs the current step from its start. A finished run is never resumed;
  running a sheet again makes a new run id.
- **One writer per run:** the process that drives a run holds an exclusive `flock` on
  `<run>/lock`. `resume`, `submit_verdict` and a second `run` refuse while it's held; `status`,
  `tail` and `report` only read.

### Limits (R8)

| Limit | Counted per | Default | Config | When reached |
|---|---|---|---|---|
| retries | step | step's `retries` (0) | run sheet | triage, else escalate |
| triage calls | step | 1 | `limits.triage` | escalate |
| nudges | model call | 2 | `limits.nudges` | escalate |
| tool rounds | model call | 12 | `limits.tool_rounds` | escalate (does not count as a nudge) |
| judge rounds | run chain (a run and its follow-ups, see R9 below) | 3 | `limits.judge_rounds` | escalate to the user |
| output to the model | tool result or capped output | 40 lines, 4 KB | `limits.output_lines`, `limits.output_bytes` | cut with a marker |

### Triage decisions (R7)

| `decision` | What the harness does |
|---|---|
| `retry` | runs the step again if `retries` are left, else escalates |
| `fix` | applies the step's `known_fixes` entry named in `fix_id` (a list of `edit`/`command` steps defined in the sheet), then retries once; no `known_fixes` or an unknown id = escalate |
| `escalate` | escalates with the model's notes |
| `done` | ignored, counts as `escalate` (only `expect` decides success) |

`finish_step.step_id` must equal the current step id, else it counts as an invalid call (a
nudge).

### Judge and fix lists (R8, R9)

- A `judge` step that fails its `packet` expect or a `checks` file pattern **always escalates**,
  whatever its `on_fail` (AT 3): a failed check is never retried into success.
- `apply_fixes` applies the `edit` entries itself, calls the model only for `edit_from_words`,
  runs each `verify`, commits the files the fixes named with the step's `commit_message`
  (through the `commit` kind, which runs `git add -- <files>` and `git commit` internally,
  not through the allowlisted argv path where both are denied), then starts
  the `then` sheet as a **new run** whose `state.json` names its `parent` run; the parent ends
  `done` with `followup=<id>`. The judge round counter is carried over the chain. A `STALE`
  status right after the commit is the expected pre-state of that follow-up run (rule 1 above).

## 6. Model calls (R2, R5-R7)

One call = one fresh conversation:

```
system: short role prompt ("You are the executor... answer only by calling finish_step")
user:   step id, title, instruction; previous result line; capped output (<= 40 lines, 4 KB)
tools:  read_excerpt, edit (edit_from_words only), finish_step, allowlisted MCP tools
```

- Tool loop until `finish_step` is called with valid arguments (JSON schema: `step_id`,
  `decision` enum, `result_line`, `notes` <= 300 chars).
- A text-only reply or an invalid `finish_step` is answered by a **nudge** in the same
  conversation; after `limits.nudges` (2) the call escalates.
- A hard cap on tool rounds per call (default 12) stops loops.
- Every tool result is capped like command output.
- `read_excerpt` only reads files the step names (resolved inside the workspace, symlinks
  checked); at most 200 lines. `edit` needs the old text exactly once.
- The whole conversation, with token counts and timings, goes to `model/<step>-<n>.json`
  (training data for a later fine-tune of the executor).
- Clients: `api = "ollama"` uses `POST /api/chat` with `tools`, `stream: false`,
  `options.num_ctx`; `api = "openai"` uses `/v1/chat/completions`. Both map to one internal
  message/tool-call type. Tests use a replay client that plays back recorded answers.

## 7. Safety (R5, R15)

- Commands are split into argv (single and double quotes, no shell; `|;&<>$\`` and newlines
  outside quotes are an error) and run in `workspace.root/workspace.cwd`.
- **Allowlist** in `harness.toml`: each entry is an argv pattern matched token by token; a
  token is a literal or a `re:` regex, and a final `*` allows any further arguments. Without
  `*` the length must match exactly.

  ```toml
  [commands]
  allow = [
    ["make", "check"],
    ["scripts/runner", "re:^[a-z0-9_]+$", "*"],
    ["git", "status", "--short"],
    ["git", "log", "*"],
    ["git", "diff", "*"],
  ]
  ```
- **Config details** (`pkg/config`): `harness.toml` is looked up at `--config`, else next to the
  sheet. Defaults: Ollama at `127.0.0.1:11434`, model `gpt-oss:20b`, context 32768, nudges 2,
  triage 1, tool_rounds 12, judge_rounds 3, output 40 lines / 4096 bytes, judge mode `stop`.
  Unknown keys are errors. `workspace.root` must exist and is stored absolute and
  symlink-free; `cwd` is relative to it (an absolute one inside it is accepted) and must stay
  inside it after symlinks; `deny` entries are made absolute against the root. `judge.command`
  must contain `{packet}`. An MCP server has exactly one of `command` and `url`. `[git] author`
  (`"Name <email>"`, default `harness <harness@localhost>`) is author and committer of the
  `commit` step: the harness's git runs without the user's git config, so it needs its own.
- **Parsing** (`execx.Split`): words split on blanks; single quotes are literal; double quotes
  allow only the escapes `\"` and `\\`. Outside quotes `| ; & < > $ \` ( ) * ? \`, a newline
  and `~` at the start of a word are errors that name the character: nothing is expanded or
  globbed, so a command never means more than it says. Unterminated quotes and an empty
  command are errors too.
- **Built-in denies** (`execx/denies.go`), checked before the allowlist and whatever it says;
  a program is matched by the basename of `argv[0]`, so `/bin/rm` and `./rm` count as `rm`:
  - launchers: `sh bash zsh dash fish ksh csh tcsh busybox env xargs nohup setsid timeout nice
    ionice exec eval command builtin time chroot unshare nsenter stdbuf flock script watch
    parallel`
  - interpreters and debuggers: `perl python python3 ruby node lua awk gawk gdb strace ltrace`
  - file writers: `find` (`-exec`, `-delete`), `tee`, `dd`
  - privilege: `sudo su doas pkexec`; deleting: `rm rmdir shred unlink`
  - network: `curl wget ssh scp sftp rsync nc ncat socat telnet ftp`
  - installers: `emerge apt apt-get dnf yum pacman pip pip3 npm npx yarn pnpm cargo gem brew
    flatpak snap`; containers: `podman docker`
  - `git` is **read-only**: the subcommand is found after the global options and must be one
    of `status log diff show rev-parse describe ls-files blame grep shortlog cat-file`;
    everything else (also aliases and subcommands added by later git versions) is denied.
    Global options `-c`, `--config-env`, `--exec-path`, `--git-dir`, `--work-tree`,
    `--namespace` are denied in every spelling; `-C <dir>` and a few argument-less flags
    (`--no-pager`, ...) are skipped; any other global option is refused, since it might take an
    argument and hide the subcommand. After the subcommand, `--output*`, `--ext-diff`,
    `--textconv`, `--open-files-in-pager` (also abbreviated, as git allows) and, for `grep`,
    `-O` are denied: they write files or run programs. Every token after the subcommand is
    checked, also after a `--` (an option operand such as `--format=--` must not hide what
    follows), so a path literally named `--output...` is refused too. Only the `commit` step kind commits,
    and only its named files.
  - `make` has no deny: it runs only if an allowlist pattern names it, as written
    (`["make", "check"]`, not `["make", "*"]` unless the project means it).
  - Allowlist literals for `argv[0]` match as written: `/tmp/make` is not `make`. The deny
    check uses the basename, the allowlist does not.
- **Environment for git** (set by `execx` for every caller): `GIT_CONFIG_GLOBAL=/dev/null`,
  `GIT_CONFIG_NOSYSTEM=1`, `GIT_NO_LAZY_FETCH=1`, `GIT_TERMINAL_PROMPT=0`, `GIT_PAGER=cat`, and
  `GIT_EXTERNAL_DIFF` removed. The repository's own `.git/config` stays in effect (a `diff`
  driver or alias there could run a program): the project and its repository are trusted.
  Deleting is never offered; the harness itself writes only in the run folder and through
  `edit`/`commit`.
- All harness-made writes and reads (edits, excerpts, run folder) must resolve inside
  `workspace.root` (symlinks resolved); `workspace.deny` lists paths that stay forbidden even
  inside it. `pkg/pathguard` does this: relative paths are taken against the root (or a base),
  a path that does not exist yet is checked through its nearest existing parent, a dangling
  symlink and a NUL byte are refused. The caller uses the returned, resolved path, never the
  input. **Known limit:** a symlink swapped in between check and use is not caught (the model
  has no way to make links, but a project script could). Code that writes must open the final
  path component with `O_NOFOLLOW`.
- **Known limit:** descendants that leave the process group (`setsid`, daemonizing) are not
  tracked or killed; only cgroups would catch them, and they need system tooling (root or a
  delegated cgroup) that a plain user binary cannot assume.
- **Known limit:** an allowed command (`make check`, a project script) can itself write
  anywhere. R15 binds what the harness and the model do; the project's scripts are trusted as
  written by their authors.
- The harness never installs software and never pushes.

## 8. MCP (R16)

- **Client:** `[[mcp.servers]]` in `harness.toml` (`name`, `command` + `args` for stdio, or
  `url` for streamable HTTP). Tools are named `<server>.<tool>` for the model and offered only
  when the step's `model_tools` lists them. Results are capped like any output.
- **Server:** `harness mcp` (stdio) offers `run`, `status`, `resume`, `report`,
  `submit_verdict`, `list_runs`. `run` starts the engine in a detached `harness run` process
  and returns the run id at once. `submit_verdict` writes `verdict.md` and `fixes.json` into the
  run's judge folder and resumes a run that waits in judge mode `stop`. Both take the run lock
  (§5), so a verdict can't race a live run.

## 9. Observability (R10, R11, R14)

`<workspace>/harness/runs/<YYYYMMDD-HHMMSS>/`: `state.json`, `events.jsonl`,
`outputs/<step>-<attempt>.log`, `outputs/<step>-<attempt>.exit` (long jobs), `model/<step>-<n>.json`,
`incidents/`, `judge/`, `report.md`, and `lock` (§5).
`harness status` shows one screen: run id and state (running, waiting on a job with its PID,
age and last status line, escalated, done), the current step, and the counters (retries,
triage calls, nudges, judge round). `harness tail` follows the events; `harness report`
rebuilds `report.md` (steps, nudges, triage calls, escalations per failure type, tokens, model
time against job time, unattended yes/no, and a compact "summary block" in Markdown meant for
pasting into a project's research notes).

Details fixed in `pkg/rundir`:
- Run id = `YYYYMMDD-HHMMSS`, with `-2`, `-3` when taken in the same second. `Create` makes
  `outputs/`, `model/`, `incidents/` and `judge/`; `List` sorts by length, then name (so `-10`
  follows `-2`); `Latest` is the last of it.
- `state.json` is written through a temp file in the same folder, fsynced, renamed, and the
  folder fsynced. Fields: `run_id`, `sheet_path`, `sheet_hash` (SHA-256 of the sheet file),
  `status` (`running`, `waiting_job`, `escalated`, `stopped`, `done`, `failed`), `step` (index)
  and `step_id`, `counters` (by step id: `attempts`, `retries`, `triage_calls`), `captured`,
  `job` (the `execx.Job` fields plus `step_id`, `attempt`, `log_path`, `exit_path`,
  `baseline_id`; only while a job is running), `parent`, `followup`, `judge_round`,
  `started_at`, `ended_at`, `version` (harness build).
- `events.jsonl`: one flat JSON object per line, fsynced after each append, with `time`
  (RFC 3339, UTC), `type`, `step` and `attempt` where they apply, and the event's own fields.
  Types: `run_start`, `step_start`, `command`, `command_end`, `job_start`, `job_status`,
  `job_end`, `expect`, `step_end`, `retry`, `triage`, `escalation`, `resume`, `run_end`; the
  fields each carries are listed in section 5 (Events).
- The lock is `flock(LOCK_EX|LOCK_NB)` on `<run>/lock`, held until `Unlock` or the end of the
  process; the error for a second locker is `run <id> is locked by another harness process`.
- Output files of one attempt: `outputs/<step>-<attempt>.log` (and `.exit` for jobs).
  Incidents: `incidents/<nn>-<step>.md`, `nn` counting the run's incidents.

Failure types in the report are the escalation reasons the harness knows (`expect_failed`,
`stale_or_not_fresh`, `no_finish_step`, `invalid_answer`, `timeout`, `killed` (job ended
without an exit file), `limit`, `check_failed`, `refused`, `capture_failed`, `edit_failed`,
`commit_failed`, `job_failed`, `status_unreliable`; `runsheet.FailureTypes` is the
authoritative list).
A sheet may map them to its own names (for example F1-F6 of [requirements.md](requirements.md) §3) with
`report.failure_names`.

CLI flags beyond the spec: `--model NAME` overrides `[model] name` for one run (A/B tests),
`--var k=v` sets a run sheet variable.

## 10. Build and delivery

`make build` stamps the git version and commit into the binary (`harness -V`), so a run's
events can name the harness build that made them. `make install` copies it to
`~/bin/harness`, where the projects that use it run it; they never build it themselves.
`make check` runs gofumpt over the repo's own `.go` files (agent worktrees under
`.claude/worktrees/` are git-ignored and skipped), `go vet` and the race tests.

## 11. Human interfaces (R17-R21, planned)

### Chat sessions (`pkg/session`)

A session is a long conversation, but built from the same parts as a run's model call
(`pkg/agent` tool loop, `pkg/tools`, guards), so a person gets the same safety as a run sheet.

- **Turn loop:** user message → model → tool calls → results → model … until the model answers
  in text without a tool call (a chat turn may end in text, unlike `finish_step` calls). A text
  answer that promises work without doing it ("I'll now …") gets one nudge (R6).
- **Tools:** `read_file` (excerpt, ≤ 200 lines), `search` (literal/regex over the workspace,
  capped), `list_files`, `edit` (exact replace), `write_file` (new files), `run` (a command
  through the policy), allowlisted MCP tools. All paths go through pathguard.
- **Permissions:** every `edit`, `write_file` and `run` creates a **permission request** with
  an id, the exact diff or argv and, for files, the hash of the file the diff was made from. It
  goes to `events.jsonl` and, while pending, to `state.json`. The turn waits until the person
  answers **that request id** through the API: `allow_once`, `allow_session` (this tool + this
  argv pattern or file for the rest of the session), `deny` (with a note sent back to the
  model). An answer for another or an old id is refused. Applying an edit re-checks the hash;
  if the file changed, the diff is made again and the person is asked again.
- **Modes:** `ask` (default), `auto_edit` (edits inside the workspace allowed without asking,
  commands still ask), `read_only` (no writes, commands or `start_run` offered). Some paths
  **always ask**, whatever the mode: `.git/`, the harness folders (`harness/`), `harness.toml`
  and run sheets, hook and editor config (`.githooks/`, `.husky/`, `.vscode/`, `.claude/`),
  plus `[session] always_ask` patterns. This also limits what a prompt injection hidden in a
  file can do. A person may allow a command outside the allowlist for the session; the
  built-in denies (§7) can't be allowed. `allow_session` grants are kept in `state.json`
  (shown in the UI, revocable) and survive a resume.
- **Interrupt:** Stop (Esc) cancels the model stream and kills a running `run` command's
  process group; a pending permission becomes `deny` with the note "interrupted"; the partial
  answer stays in the conversation, marked interrupted, and the model is told at the start of
  the next turn. A turn cut off by a crash is marked the same way on resume.
- **Restart:** sessions run inside the server. On start it reloads every session whose
  `state.json` says `waiting_permission` and offers the stored request again (re-rendered if the
  file's hash changed). Nothing is ever allowed automatically after a restart.
- **Context budget:** token counts come from the model's reported counts (estimated before a
  call). Compaction starts when the **next** call's estimated size (history + the new message
  + the expected tool results + room for the summary call itself) would pass ~70 % of the
  context. It replaces the oldest turns by a summary (one call to the `compaction` role, R21),
  keeps the system prompt, the last N turns and pinned items, and stubs large tool results in
  the kept turns ("[output of run: 312 lines, see log]"). Pinned items (`@file`) are capped
  (default 25 % of the context; bigger files are attached as an excerpt with a note).
  `conversation.jsonl` keeps the full history; the summary is added as a marker entry, nothing
  is overwritten. The person sees a "compacted" notice and the context meter.
- **MCP tools in chat:** `[session] mcp_tools` in `harness.toml` lists the tools a chat may
  offer; only the person edits it, never the model.
- **Folder:** `<workspace>/harness/sessions/<id>/` with `state.json`, `events.jsonl`,
  `conversation.jsonl`; resumable; `harness sessions export` writes training data.
- **Links to runs:** a tool `start_run(sheet)` (needs permission) and "open session from
  incident", which preloads the incident and the step's log tail.

### Model roles and profiles (R21)

```toml
[models.local]                      # profiles
api = "ollama"
endpoint = "http://127.0.0.1:11434"
name = "gpt-oss:20b"
context = 32768

[models.claude-fast]
api = "anthropic"                   # Messages API with tool use
name = "claude-haiku-5-5"
api_key_env = "ANTHROPIC_API_KEY"   # read from the environment, never stored

[models.claude-strong]
api = "anthropic"
name = "claude-sonnet-5-5"
api_key_env = "ANTHROPIC_API_KEY"

[roles]                             # role = profile, or a fallback chain
executor   = "local"
triage     = ["local", "claude-strong"]
chat       = "local"
compaction = "claude-fast"
summary    = "local"

[external]                          # limits per run and per session
max_calls = 20
max_tokens = 200000
local_only = false                  # true: every role uses its first local profile only
```

- `pkg/model` gets a third client, `anthropic` (Messages API, native tool use, streaming,
  prompt caching for the fixed system prompt and tools). The implementer reads the Claude API
  reference (`claude-api` skill) for current model ids, parameters and caching rules.
- `pkg/agent` asks a small **router** for the client of a role. A failure that ends a call
  (limits reached, invalid answers, a transport error) moves to the next profile of the chain,
  writes a `model_fallback` event and retries the call from scratch. A `done` from any model
  still counts as `escalate`: only `expect` decides success.
- Every call records `role`, `profile`, `external`, tokens in and out and a cost estimate from
  a price table in the config; `report.md` splits local against external.
- The single `[model]` table of earlier configs stays valid: it becomes the `local` profile
  with every role mapped to it.
- The judge role can use a profile instead of a command (`[judge] profile = "claude-strong"`),
  with the packet's text files in the prompt; images need a model that reads them.

### `harness serve` (`pkg/server`)

- `net/http`, **one server per workspace**, bound to `127.0.0.1` on a free port. Port, PID and a
  random token go to `<workspace>/harness/serve.json` (mode 0600); the CLI and the VS Code
  extension read it and send `Authorization: Bearer <token>`.
- **The server runs commands and edits files, so any way around its auth is code execution.**
  Hence, for every request: the `Host` header must be `127.0.0.1:<port>` or `localhost:<port>`
  (stops DNS rebinding); non-GET requests need a matching `Origin` (or none, for non-browser
  clients with the bearer token); no CORS. The browser never sees the token: `harness serve`
  prints a login link with a **one-time code** (single use, expires after 2 minutes) that is
  exchanged for an `HttpOnly`, `SameSite=Strict` session cookie. SSE (`EventSource` can't send
  headers) authenticates with that cookie. Tokens and codes are never logged.
- **REST:** `/api/runs` (list, start, get, resume, stop, answer escalation, submit verdict),
  `/api/sessions` (list, create, get, send message, answer permission, set mode, set model,
  stop, resume),
  `/api/sheets` (list run sheets in the workspace, dry-run plan).
- **Live:** `GET /api/runs/{id}/events` and `/api/sessions/{id}/events` as server-sent events.
  Each event's SSE `id` is its line number in `events.jsonl`; a reconnect with `Last-Event-ID`
  replays from the next line, then follows the file (a partial last line is held back until
  its newline). Model tokens stream as `delta` events on a **live-only** channel: they are not
  written to `events.jsonl` (the finished text is, in `conversation.jsonl` and a `turn_end`
  event), so replay and `report` stay small. The files on disk stay the single source of truth; the server holds no state
  a restart would lose.
- Runs started through the API use the same mechanism as MCP `run`: a detached `harness run`
  process (own session) that holds the run lock and does all writing; the server only reads the
  run folder. After a restart the server finds runs by listing the runs folder and checking
  each `state.json` PID (`Alive`). Several runs in one workspace are allowed (separate folders);
  the UI warns when two touch the same sheet. Sessions run inside the server process and are
  resumable from their folder.

### Web UI (`web/`)

TypeScript with a small framework (Preact + Vite), built by `make web` into `pkg/server/dist`
and embedded with `go:embed`, so the binary has no runtime dependencies. The chat lives in a
package of its own (`web/chat`) that is built twice: into the web UI and into the VS Code
webview bundle. Views: runs list, run
detail (step timeline, live job state, output tail, model calls, incidents with actions,
report), chat (streaming, tool cards, diffs, permission prompts), sessions list. Light and dark
mode, phone width. The built files are committed so `go build` works without Node.

### VS Code extension (`vscode/`)

TypeScript, VS Code API only (works in VSCodium), packaged with `vsce` as a `.vsix`:
- a chat view in the side bar: a webview with the `web/chat` bundle and a strict CSP. The
  webview never talks to the server; it posts messages to the **extension host**, which holds
  the token and talks to the API (REST and SSE) and passes events back;
- edit permission requests open a **native diff editor**: the real file on the left, the
  proposed content on the right through a `harness-proposed:` text document provider, with
  Accept / Reject actions. Accept sends the request id and the file hash the diff was made
  from; a changed file gets a "stale diff" answer and a fresh diff. File:line references are
  links;
- a native **Runs** tree view with live state, commands *Start run sheet*, *Resume*, *Stop*,
  *Open output*;
- it finds or starts `harness serve` for the workspace and reads its token.

```mermaid
flowchart LR
    Web["web UI<br/>(browser)"] -- "REST + SSE" --> Serve
    Ext["VS Code extension"] -- "REST + SSE" --> Serve
    CLI["harness CLI"] --> Engine
    Serve["harness serve"] --> Engine["engine (runs)"] & Session["session (chat)"]
    Session --> Agent["agent + tools<br/>(same guards)"]
    Engine --> Agent
    Serve -. "detached harness run" .-> Engine
    Engine & Session --> Disk[("run and session<br/>folders")]
    Serve -- "follows events.jsonl" --> Disk
    Agent -- "role router (R21)" --> Local["local model"] & Ext["external model<br/>(Claude API)"]
```

## 12. Specialised models with LoRA (R22, planned)

The harness owns the data and the quality gate; training, conversion and serving are external
commands from the config, so a change of trainer or model server is a config change.

```mermaid
flowchart LR
    Runs[("run and session<br/>folders")] --> Export["harness lora dataset<br/>verified calls only,<br/>scrubbed, split by run"]
    Export --> DS[("dataset<br/>train + held-out")]
    DS --> Train["train command<br/>(e.g. trainer in a<br/>ROCm container)"]
    Train --> Adapter[("adapter")]
    Adapter --> Convert["convert / deploy command<br/>(e.g. GGUF LoRA → Ollama,<br/>or llama-server --lora)"]
    Convert --> Eval{"harness lora eval<br/>base vs adapter<br/>on held-out replays"}
    Eval -- "beats base,<br/>no regressions" --> Promote["promote:<br/>register a model profile"]
    Eval -- "else" --> Reject["reject, keep the report"]
    Promote --> Roles["roles can use it<br/>(R21 fallback chains)"]
    Roles -. "new runs" .-> Runs
```

### Pieces

- **`pkg/lora/dataset`:** reads `model/<step>-<n>.json` and session conversations, joins each
  call with the outcome events that follow it (next attempt's `expect`, `verify`, permission
  answers, reverts, a person's confirmation of an escalation) and keeps calls whose label the
  outcome proved (R22: a failed `retry` that was then escalated is relabelled `escalate` and
  marked `relabelled`). Roles in v1: `triage`, `edit_from_words`, `chat`. The manifest has the
  count per label; `[lora] min_per_class` (default 30) must be met before training.
  Near-identical prompts (same step and same capped output) are deduplicated across the split.
  This needs each `model/*.json` to store the rendered request (system prompt, messages, tools)
  and the template id (task 3a). Output: chat JSONL
  (`messages` with `role`, `content`, `tool_calls`, tool results), one file per role, plus a
  manifest (counts per decision, source runs, hash). Rendering to the model's own chat
  template is the trainer's job, so the dataset stays model-neutral; the manifest records the
  template the trainer must use. Scrubbing: the configured secret patterns, API-key-like
  strings and absolute home paths are replaced. Tool results (file contents, command output)
  may still hold private data that no pattern catches: the dataset stays in the workspace and
  is the owner's to review. External-model answers are marked `teacher: <profile>` and only
  exported with `[lora] allow_teacher = true` (default `false`: check the provider's terms on
  training with its outputs first); they never go into the held-out set.
- **Trusted commands:** `[lora] train_command` (argv template with `{dataset}`, `{base}`,
  `{out}`, `{config}`) and `[lora] deploy_command` (`{adapter}`, `{base}`, `{name}`) come only
  from `harness.toml`, the owner's file. They are argv lists, not strings: each placeholder is
  substituted as exactly one argument, no shell, and `{name}` must match
  `^[a-z0-9][a-z0-9._-]{0,63}$`. They don't go through the run-sheet allowlist (they are
  trusted like the config itself) but the built-in denies of §7 still apply, and they are logged
  like any command.
- **Train:** the pipeline is a built-in run sheet `lora-train` (export → train → convert →
  eval) that uses an internal step kind `config_command`; user run sheets can't use that kind.
  Training runs like a `long_command` with its own run folder: detached, resumable, logged.
- **Deploy:** the deploy command makes the adapter servable and prints the model name it
  registered (validated with the same pattern). There is no config include: the registry is the
  source. On load, `pkg/config` adds every **promoted** adapter in
  `<workspace>/harness/lora/*/manifest.json` as a profile `lora:<name>` (its base profile's
  endpoint and api, the registered model name), so roles can name it.
- **Eval (`pkg/lora/eval`):** a single-call, teacher-forced replay: each held-out call's
  recorded context goes through `pkg/agent` against a profile, and only that call's answer is
  scored (not a new multi-step run). Scores: decision exact match and a confusion matrix
  (triage), valid `finish_step` rate, nudges per call, and for `edit_from_words` the `verify`
  result after applying the edit to a scratch checkout **at the recorded commit**; plus a
  regression set from other roles.
  - **Parity:** before scoring, the request is rendered with the serving template and compared
    with the template id in the dataset manifest; a mismatch stops the eval.
  - **Noise:** temperature 0, a fixed seed and `[lora] repeats` (default 3) per call, because
    GPU inference is not fully deterministic; seed and repeats are recorded.
  - **Promote rule:** at least `[lora] min_heldout` calls (default 100), a **paired** comparison
    (same calls, base against adapter) with a bootstrap lower bound of the gain above
    `min_gain`, and no regression-set loss beyond `max_regression`. Otherwise rejected.
  - **Stale baselines:** the base score is stored with the base model's digest and measured
    again when the digest changes.
  Results go into the adapter's manifest and an `eval.md`.
- **Registry:** `<workspace>/harness/lora/<name>/manifest.json` (base model and digest, dataset
  hash, trainer command and version, template, metrics, status). `harness lora list` shows
  them.

### What the research found (2026-12-19)

| Fact | Status |
|---|---|
| Unsloth supports AMD gfx1100 (RX 7900 class) on Linux with 4-bit bitsandbytes; image `unsloth/unsloth-rocm` | *checked* in AMD's and Unsloth's docs; not yet run on this card |
| QLoRA memory on 16 GB: 7-8B comfortable, 14B tight, gpt-oss-20b ~14 GB on NVIDIA and unproven on Radeon | *checked* (gpt-oss figure, Unsloth docs); the rest *expected* |
| Ollama `ADAPTER` documents safetensors adapters for Llama, Mistral and Gemma; Qwen2.5 and gpt-oss adapters unconfirmed; a GGUF LoRA (llama.cpp `convert_lora_to_gguf.py`) is the safer format | docs *checked*; Qwen/gpt-oss *unknown* |
| `llama-server --lora` loads several adapters and can change their scale at runtime | *checked* (README) for `--lora`; runtime endpoints *expected* |
| The host has no ROCm userland, so training needs a container with `/dev/kfd` and `/dev/dri` | *checked* on this machine |
| A narrow skill (retry/fix/escalate) needs ~200-500 clean examples to show gains, 1-3k is comfortable; label quality beats volume | *expected* |

**First target:** `qwen2.5:7b-instruct` for the `triage` role (small, good at tool calls,
mainstream in llama.cpp), then 14b; gpt-oss-20b later. **Risks:** the Ollama adapter path for
Qwen, a chat-template mismatch between training and serving, a quantized base drifting from
the trained base, a dataset skewed towards one decision, and fast-moving ROCm versions. The eval gate is what protects against all of
them: an adapter that doesn't measurably help is never promoted.

## 13. Exit codes

`0` done, `1` error (bad sheet, config, internal), `2` step failed with `on_fail: stop`,
`3` escalated (waits for a person or a verdict).
