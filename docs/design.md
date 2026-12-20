# Design

How the harness is built and why. The requirements are in
[requirements.md](requirements.md) (R1-R24, acceptance tests §6);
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

| What | Where | Documented in |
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
| `pkg/mcpserver` | `harness mcp`: drive runs over MCP (R16); sits on `pkg/cli` for the detached start and the status |
| `pkg/session` *(planned)* | interactive chat sessions: turn loop, permissions, compaction, session folder (R17) |
| `pkg/server` *(planned)* | `harness serve`: HTTP API, SSE event streams, token auth, embedded web UI (R18, R19) |
| `web/` *(planned)* | the web UI source (TypeScript); built into `pkg/server/dist` and embedded (R19) |
| `vscode/` *(planned)* | the VS Code / VSCodium extension (TypeScript), packaged as a `.vsix` (R20) |
| `pkg/lora` *(planned)* | dataset export, eval replays, adapter registry (R22) |
| `pkg/sandbox` *(part 1 built)* | rootless podman containers for commands: podman client, the container lifecycle of an attempt, mounts and flags, log decoder (R23, §14) |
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
| `judge` | `packet` (command + `expect`), `packet_path`, `checks` (file `contains` patterns) | no (cloud) |
| `apply_fixes` | `fixes` (path to `fixes.json`, default the last judge's), `verify`, `commit_message`, `then` (follow-up sheet) | no |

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
  `last_line` reads the file **backwards from its end** (`capout.LastLineOfFile`) up to the
  previous newline, so it always sees the complete last non-blank line, of any length up to
  16 MiB; a longer one fails the check with a clear reason. The `last_line` the engine shows
  in events, incidents and triage is that complete line too. `capture` uses the in-memory
  tail and skips its first line when the tail was cut, as that line may be a fragment.
- `Check` lists **every** failed check, one short reason each, for the incident file. Patterns
  are compiled once by `Compile` when the sheet is loaded.
- Capped output (`capout.Cap`) keeps the **last** lines, cut at a line (or, for one huge line,
  UTF-8) boundary, behind a one-line marker `[cut N lines, M bytes at the start; the full output
  is in the run folder]`. The marker is not counted against the limits.

Details fixed in `pkg/runsheet`:
- One flat `Step` type serves all kinds; unknown fields are errors in a sheet. `fixes.json` is
  different, it comes from outside the harness (a judge, a person, a tool): `{"steps": [...],
  "commit_message": "..."}` (R9). `ParseFixList` reads the steps as R1 steps of kind `edit` and
  `edit_from_words` only and checks them with the sheet's own rules (`validateStep`: ids that
  name files, the fields of the kind, `verify` required for `edit_from_words`), plus: `new` of an
  `edit` must be present (`Step.New` cannot tell missing from empty, so the raw JSON is looked
  at) and differ from `old`; `known_fixes`, `capture` and `model_tools` are refused; at most
  `limits.fixes_per_round` steps and a commit message of at most 1000 bytes. Unknown JSON
  fields are ignored; a missing required field or a wrong type rejects the whole file. The steps
  come back with defaults filled in and regexes compiled but **variables not expanded**: the
  list is data, so `${x}` in it is text. `on_fail`, `retries` and `timeout` of a fix step are
  not used, the `apply_fixes` step's timeout applies.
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
  output (and the values of an MCP caller, below), so in regex fields (`done`, `fail`, `status_id`, `capture`, and every `expect` regex
  including `verify`, `packet` and `checks`) they are inserted with `regexp.QuoteMeta`; in
  `command`, `file`, `old`, `new`, `message` and the like they stay plain.
- A field set on a kind that does not use it (`command` on an `edit`, `status` on a `command`)
  is a load error, also in `known_fixes` steps.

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
  it ends writes the exit code and the end time (Unix nanoseconds, second line) to the exit
  file (temp file + rename). So the exit code survives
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
    (the path must not exist yet), `execx.ReleaseJob` creates the file (`O_EXCL`, so never
    through a symlink) and makes it durable: it fsyncs the file and its folder. The engine
    records the job between the two, so a crash in between can never leave a job running that
    no state knows (§5, `long_command`). The log is opened with `O_NOFOLLOW`, as the wrapper and
    the job append to it through that descriptor.
  - `LogPath` and `ExitPath` must be absolute, and **`ExitPath` must not exist**: the engine
    uses a fresh path per attempt (`<step>-<attempt>.exit`), so an old file can never pass for
    the result of this job.
    Two attempts could only share one not-yet-existing path if they ran at the same time, and
    they cannot: one harness process holds the run lock while it starts jobs.
  - **Failed start:** everything that can fail (the boot ID) is read before the wrapper starts.
    If reading the start time fails afterwards, the wrapper gets SIGTERM, so it stops the job's
    own process group, and is waited for (at most its kill grace plus 5 s, then SIGKILL).
  - **Signals go through a pidfd:** `execx.SignalJob(job, sig)` opens a pidfd for the recorded
    PID **first**, then checks the identity (boot ID and start time below, not a zombie), then
    sends the signal with `pidfd_send_signal`. A PID reused before the open fails the identity
    check; one reused after it cannot be reached through the pidfd. The engine has no
    `kill(pid)` anywhere. Without pidfd support (before Linux 5.3, or a sandbox that forbids
    it) `SignalJob` sends nothing and returns `ErrNoPidfd`: the step then fails with an
    internal error (exit 1), because a stop that might hit an unrelated process is worse than
    no stop. (Same rule as the degraded mode of process groups above, which only signals the
    leader through `os.Process`.)
  - **PID reuse:** `Alive` is true only if the process is not a
    zombie (`Z`), the kernel boot ID (`/proc/sys/kernel/random/boot_id`, stored in the `Job`)
    is the same, and field 22 of `/proc/<pid>/stat` (start time in clock ticks since boot)
    equals the recorded one. The stat line is parsed after its last `)`, because the command
    name in field 2 may contain spaces and parentheses.
  - `Job.Wait()` works only in the process that started the job; after a resume the job is
    polled with `Alive` and the exit file read with `ReadExitFile` (code and end time; missing =
    still running or killed, garbage or no end time = error).
- **Waiting** is event-based: `Wait()` on the wrapper while this harness process started it;
  after a resume, a liveness check (`/proc` start time and boot ID) every few seconds. The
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

### Engine details (`pkg/engine`)

- **API:** `New(Options)` rejects a sheet with a kind that is not implemented yet (`kind X is
  not supported yet`). `Run(ctx)` starts a new run folder, `Resume(ctx)` continues one,
  `Plan()` lists what a sheet would do (`--dry-run`). The `Outcome` is `done` (exit 0),
  `stopped` (2) or `escalated` (3); anything else is a Go error (exit 1). `Options.Model` is the
  model client (nil = no model; see "As built: the engine's model calls" in §6), `Options.Triage`
  a `Triager` that replaces the model-backed one; `Clock` and `AliveInterval` can be replaced
  in tests.
- **Where things run:** commands in `workspace.root/workspace.cwd`; `edit` and `commit` paths
  are taken relative to the same directory (`pathguard.ResolveFrom`), so a path in a sheet
  means what it means to the commands. `expect` file checks use that directory as base.
- **Attempts and retries:** each start of a step is an attempt (`counters.<step>.attempts`) and
  names its files (`outputs/<step>-<attempt>.log`); a resume starts a new attempt without
  counting a retry. `on_fail: retry` retries up to `retries` without asking the model; after
  that (or for `stop`/`escalate`) the Triager is asked once per `limits.triage`. Its `retry`
  needs a retry left (else escalate); `fix` runs the `known_fixes` entry, then retries once
  (counted as a retry); `escalate`, `done`, a failing Triager and an unknown fix all end the
  step. Then `on_fail: stop` stops the run (`stopped`, exit 2) and the others escalate.
- **Failure reasons** (event `step_end.reason`, incident, `Outcome.Reason`): the judge's
  `awaiting_verdict`, `judge_failed`, `judge_rejected`, `judge_rounds_exhausted`, `fixes_not_applied` and `recovery_required` (see
  "Judge and fix lists" below), `expect_failed`,
  `timeout`, `refused` (policy or parse error; the reason is in the incident),
  `capture_failed`, `edit_failed`, `commit_failed`, `job_failed` (a `fail` pattern, or the job
  ended without `done`), `stale_or_not_fresh`, `killed`. Output the harness could not read to
  its end (`Incomplete`) fails `expect` too.
- **Events** (fields besides `time`, `type`, `step`, `attempt`): `run_start` (`sheet`,
  `sheet_hash`, `version`, `steps`), `step_start` (`kind`, `title`, `fix_of` for a fix step),
  `command` (`command`, `log`), `command_end` (`exit`, `last_line`, `duration_ms`, `timed_out`,
  `incomplete`, `group_not_cleaned`), `job_start` (`command`, `pid`, `log`, `exit_file`,
  `baseline_id`), `job_status` (`last_line`, `id`, `verdict`: pending, done or failed),
  `job_end` (`exit` and `ended_at`, or `reason` when it was stopped or killed), `expect` (`passed`,
  `failures`), `step_end` (`ok`, `reason`), `retry` (`retry`, `retries`, `why`), `triage`
  (`decision`, `fix_id`, `notes`), `escalation` (`reason`, `incident`), `resume`
  (`from_status`, `job`), `fixes_applied` (`edits`, `files`, `commit`), `followup` (`run`, `sheet`), `judge_round` (`round`, `dir`, `mode`), `verdict`
  (`round`, `verdict`, `fixes`), `run_end` (`status`, `reason`, `incident`).
- **Incident file** `incidents/<nn>-<step>.md`: title (`step: title`), a list (run, step and
  kind, attempt, reason, on_fail, command, path of the full log), `## Failures` (one line each),
  `## Output` (capped to `limits.output_lines`/`output_bytes`, in a `~~~~` fence) and, if there
  were any, `## Triage notes`. It is written for `stop` as well as for `escalate`.
- **`edit`:** the path is resolved by pathguard (a link inside the workspace is resolved to its
  target), the file is opened with `openat2` below the workspace root (see §7), must be a
  regular file and `old` must occur exactly once (the incident says how often it did); the new
  content goes through a temp file in the same folder and a rename, with the old mode, and the
  edit is dropped if the file changed since it was read. The file is not rolled back when
  `verify` fails.
- **`commit`:** commits exactly the named files, through `execx.Run` without the policy (the
  policy denies `git add` and `git commit` for everybody else), with `GIT_LITERAL_PATHSPECS=1`
  (a file named `*` is a file, not a glob):
  1. a path is absolute (taken as it is) or relative (to the working directory); it goes through
     pathguard (root and deny list); a path outside the workspace or denied fails with
     `refused`;
  2. a path must be a regular file (Lstat on the path as written, before symlinks are resolved:
     a symlink or a directory fails with `commit_failed`), or a **tracked file that is gone**,
     which commits its deletion; a missing file that git does not track fails;
  3. a named file that **already has staged changes** (`git diff --cached` on the named paths)
     fails the step with `commit_failed` before anything is added. We chose failing over
     committing the staged version or over overwriting the index: either would commit
     something other than what the person staged, or lose it. It also means the cleanup below
     only ever undoes what this step added;
  4. `git add -- <files>`, then `git diff --cached --name-only --no-renames -z` must list nothing
     but the named files (and at least one). Any other staged change, say one staged earlier
     by a person, makes the step fail with the files named in the incident, and the named
     files are unstaged again (`git reset -q -- <files>`; the foreign staged file is left alone);
  5. `git commit -q -m <message> -- <files>`; if it fails the named files are unstaged too.
  Author and committer are `[git] author` of the config (`GIT_AUTHOR_*`, `GIT_COMMITTER_*`),
  passed to these git commands only: execx gives git an environment without the user's config.
  A named file that has no changes is no error as long as another named file has.
- **`long_command`:** both the command and the `status` command go through the policy before
  anything starts (a refusal is the step's failure). With `fresh`, the baseline status runs
  first (its exit code and `done`/`fail` are ignored; only the id is read).
  - **Unreliable status:** a status command that was refused by the policy, could not be started
    (exit code 127: not found, not executable), timed out, whose output was **truncated** (more
    than the 8 MiB kept) or is `Incomplete` is *unreliable*; any other exit code alone is never
    a reason. Before the start
    (the baseline) it fails the step with `status_unreliable`: an empty baseline comes only
    from a reliable status without an id, never from a failed read, or an old `done` could pass
    as fresh. After the start an unreliable status is ignored: no verdict, the wait goes on, the
    `job_status` event carries `unreliable`. If the settle window ends with the last status
    unreliable, the failure is `status_unreliable` too (a poll that was only cut short by the end
    of the window does not count once an earlier poll was reliable).
  - **Bounded polls:** every status command runs for at most
    `min(10 min, time left until the step's deadline, or until the end of the settle window)`.
    When the deadline passes during a poll, the expiry is handled like any timeout: the verdict
    is saved, then the wrapper is signalled (abort verdict below).
  - **Launch handshake** (a crash must never leave a job no state knows, nor start two, nor
    lose one that ran). The job record has four phases, each saved before the next step:
    (a) `launching` (attempt, log, exit and go paths), `waiting_job`; (b) `execx.StartJob`
    starts the wrapper with `--go-file`: it runs nothing until that file exists; (c) `started`:
    PID, start time and boot ID, `job_start` written; (d) `releasing`, saved **before** the go
    file exists, so from here on the state says "this job may have run"; (e) `ReleaseJob`
    creates `<exit-path>.go` and fsyncs the file and its folder; (f) `running`.
    A failure to write at any stage stops the run before the next one.
    On a resume:
    - `launching` or `started` (and no go file): the command never ran. The attempt is
      **abandoned** (event `job_abandoned`); a wrapper that was recorded and lives is killed
      through its pidfd (it has started nothing, so no process group is left), one that was not
      recorded ends on its own after the go timeout (30 s). A new attempt (new number, new
      files) starts. Abandoned attempts are not counted as retries.
    - `releasing` or `running`: the job may have run (the go file can exist and the wrapper
      can have started the command even if the file is lost in the crash), so it is **never
      abandoned**: with the wrapper alive the run re-attaches, with the wrapper gone the exit
      file is read, and a missing exit file means `killed`, never a second run. A job that
      never got its go file thus ends as `killed` once its wrapper gave up; `on_fail` decides
      what follows.
    We chose judging over completing the release on resume (creating the missing go file)
    because the file might be created in the very moment the wrapper gives up.
  - The job gets `outputs/<step>-<attempt>.log`, `.exit` and `.exit.go` (absolute, new per
    attempt). Waiting: `Job.Wait` in a goroutine when this process started the job, else
    `Alive` every `AliveInterval` (3 s); `status` every `poll`.
  - **Deadline and late resume:** the deadline is the recorded start time plus `timeout`. A
    resume first checks whether the job already ended (wrapper gone): it is then settled
    before any timeout is armed and judged by the **end time in its exit file**: ended after
    the deadline = `timeout`, ended before it = judged on its merits (status, `expect`), however
    late the resume is. The same check decides the race where the timer fires just after the
    job ended. A job still running past its deadline at the resume is aborted as `timeout`.
  - **Timeout adjudication:** a recorded `timeout` abort is provisional. When the wrapper has
    ended (after SIGTERM, or SIGKILL after the grace period; on a resume the same), the exit
    file is read: its end time at or before the deadline means the job ended in time and only
    the exit file came late, so the abort is dropped (event `timeout_overruled`) and the job
    is judged on its merits (exit code, status, `expect`). No exit file, or an end time after
    the deadline, stays `timeout`. Other aborts (fail pattern, stale) are final.
  - **Abort verdict:** when the engine decides a job failed (a `fail` match on a status with
    a new id, or `timeout`, counted from the job's recorded start time so a resume keeps the
    deadline), the reason goes into `state.json` (`job.abort`, `job.abort_detail`) **before**
    the wrapper is signalled. A resume that finds it signals again and returns that failure,
    whatever the job did meanwhile: exit 0 or a `done` status never overrule it. The wrapper
    gets SIGTERM (it forwards it to the job's group and sends SIGKILL to the group itself 10 s
    later); if it has not ended after `JobKillGrace` (30 s) it gets SIGKILL too. That ends the
    wrapper but not necessarily the job: only a wrapper that ignores SIGTERM *and* has not
    escalated can leave job processes behind.
  - Once the job has ended: no exit file = `killed`; then the status is polled until it says
    `done` or `fail`, for up to `settle` (every `settle/5`, at most every `poll`); never done =
    `stale_or_not_fresh` if no status ever had a new id, else `job_failed`; done = `expect` on
    the job's log (the whole file, see §3) and exit code, then `capture`.
  Cancelling the context leaves the job running and the state `waiting_job`.
- **Writes that fail:** any failure to write `state.json` or `events.jsonl` ends the run
  **at once** with an internal error (exit 1), before the next command, job start, edit or
  commit. Every write returns its error to a caller that stops; nothing is remembered for later.
  Checkpoints go before side effects: `step_start`, the attempt counter and the job record are
  written before what they announce.
- **Cursor:** `step` (index) and `step_id` move together in the one write that also records the
  finished step's captured values and clears its job. A cursor at index 0 (before the first
  step) and one past the last step (`step_id` empty: all steps passed, `run_end` not yet
  written) are valid: the resume starts at the first step, or ends the run as `done` without
  running anything.
- **Effective inputs:** `state.json` keeps the effective variables (sheet `vars` with the `--var`
  overrides) and a SHA-256 of the effective config (as JSON). A resume uses the stored
  variables; `--var` values that differ from them, a changed config or a changed sheet are
  clear errors. The run lock is taken before `state.json` is looked at, also by `Run`.
- **Resume checks:** the run is not `done`/`failed`, the sheet file hash and the config hash
  equal the stored ones, the `--var` values (if any) equal the stored variables, and the cursor
  names the sheet's step at that index. A torn last line of `events.jsonl` is cut off first
  (§9).
- **`known_fixes`** are expanded once, together with the step (`Step.Resolve`); the fix steps
  run as they are, so `$$` in a fix is not expanded a second time.

### Limits (R8)

| Limit | Counted per | Default | Config | When reached |
|---|---|---|---|---|
| retries | step | step's `retries` (0) | run sheet | triage, else escalate |
| triage calls | step | 1 | `limits.triage` | escalate |
| nudges | model call | 2 | `limits.nudges` | escalate |
| tool rounds | model call | 12 | `limits.tool_rounds` | escalate (does not count as a nudge) |
| tool calls | model answer / model call | 8 / 24 | `limits.tool_calls_per_response`, `limits.tool_calls` | the call beyond the first 8 of an answer is not run and answered with an error; the 25th of a call ends it with `limit` |
| time | model call | 5 min | `limits.model_call_timeout` (an `edit_from_words` step: its `timeout`) | the call ends with an error, the step escalates or fails |
| model answer size | HTTP answer | 8 MiB | `model.max_response_bytes` | the answer is not read, the call fails |
| judge rounds | run, carried over the chain of follow-up runs (`then`) | 3 | `limits.judge_rounds` | escalate to the user |
| output to the model | tool result or capped output | 40 lines, 4 KB | `limits.output_lines`, `limits.output_bytes` | cut with a marker |

### Triage decisions (R7)

| `decision` | What the harness does |
|---|---|
| `retry` | runs the step again if `retries` are left, else escalates |
| `fix` | applies the step's `known_fixes` entry named in `fix_id` (a list of `edit`/`command` steps defined in the sheet), then retries once; no `known_fixes` or an unknown id = escalate |
| `escalate` | escalates with the model's notes |
| `done` | not offered to triage; if one comes anyway it counts as `escalate` (only `expect` decides success) |

Each role is offered only its own decisions in the `finish_step` schema and in `ParseFinish`:
triage `retry`, `fix` (only when the step has known fixes) and `escalate`; `edit_from_words`
`done` and `escalate`. Any other decision is an invalid call (a nudge).

`finish_step.step_id` must equal the current step id, else it counts as an invalid call (a
nudge). Fields the schema does not have are ignored: small models add some, and only a missing
or wrongly typed required field is invalid.

### Judge and fix lists (R8, R9)

- A `judge` step that fails its `packet` expect or a `checks` file pattern **always escalates**,
  whatever its `on_fail` (AT 3): a failed check is never retried into success. In general a
  judge step skips retries and triage and `giveUp` escalates it, never stops it quietly.
- **A judge round (as built, task 4).** `runJudgeStep` (`pkg/engine/judge.go`): when
  `state.judge_wait` names this step, go straight to the verdict (resume). Else check
  `limits.judge_rounds` (`judge_rounds_exhausted`), run the packet command and its `checks`
  (`checkExpect` with the files of the step: the summary's PASS lines), check that
  `packet_path` exists, number the round (`judge/round-<n>/`, `request.md` with the packet
  path, the end of each checked file, what to decide and the `harness verdict` /
  `harness resume` commands), and save `judge_round` (and, in mode `stop`, `judge_wait`) in
  one write before anything else happens. Mode `stop` then ends the step with
  `awaiting_verdict`, and the engine's usual escalation writes the incident (it holds the
  line `waiting for a verdict in <dir>; then harness resume <id>`), exit 3. Mode `call` splits
  `judge.command` into arguments first, then replaces `{packet}`, `{round}` (the number),
  `{run}` and `{verdict_dir}` inside each argument (one `strings.Replacer` pass, so a value is
  never searched again), checks the result against the allowlist and runs it under the step's
  `timeout`; an exit code other than 0 is `judge_failed`. The command line in events and
  incidents shows each argument in quotes, so a path with a space is visibly one argument.
- **Where the verdict lives (R8: "back from the packet").** `request.md` is always in the round
  folder (`judge/round-<n>/`, the run's own). `verdict.md` and `fixes.json` are read from the
  *verdict folder*: `judge.verdict_dir` with `{packet}`, `{round}` and `{run}` replaced, resolved
  by the guard (inside the workspace, not denied) and made if missing; without the key it is
  the round folder. The state's `judge_wait` holds both folders (`dir`, `verdict_dir`).
  `harness verdict` (`SubmitVerdict`) writes into the verdict folder too. Both files are read
  with `tools.ReadFile`: no symlink on the way (the file itself included: a link to another
  workspace file is refused, not followed), a regular file with exactly one hard link, a
  limit-plus-one read. Both are on the protected list (§7), so a fix list cannot rewrite the
  judgement that asked for it.
- **Only an answer to this request counts.** Before `request.md` is published, a `verdict.md` or
  `fixes.json` already in the verdict folder (a folder shared between rounds, a crashed earlier
  attempt) is moved, by name and without reading or following it, into
  `judge/round-<n>/stale/` (a taken name gets a number; a symlink or a file with other hard
  links is moved like any file and keeps its target and its other names; a move that fails
  refuses the round). Only then are the verdict and fix-list paths protected from untrusted
  edits: protection follows symlinks, so a stale link must be gone first, or it would protect
  its target instead of the path the new verdict is written to. And a verdict is accepted only if its file's modification time, read from the
  opened file that is then read (`tools.ReadFileNotBefore`), is not before the request's: an old
  file moved into place or given an old time fails the step as `judge_failed` ("older than what
  it answers"), and in mode `stop` the wait stays so the file can be written again. "Not
  before", not "after", because file times are as coarse as the kernel's clock tick and a
  verdict written at once would otherwise be refused.
- **A round folder is reused after a crash.** The folder is made before the round is saved; a
  crash in between leaves it, and the resume numbers the same round again and replaces
  `request.md` in it.
- **The verdict** is `verdict.md` in the round folder: first non-blank line `APPROVED` or
  `CHANGES REQUIRED` (case does not matter; R8's words), then free text. It is read, and
  `fixes.json` beside it, through `tools.ReadFile` (the guard; 64 KiB and `limits.fix_bytes`),
  and a fix list is parsed with `ParseFixList` at once, so a bad one fails the judge step,
  not the later `apply_fixes`. A file that is not there is "no verdict yet" (stop) or
  `judge_failed` (call). In mode `stop` an unusable verdict leaves `judge_wait` in place so the
  file can be corrected; a verdict that was read, whatever it says, ends the wait. `APPROVED`
  clears `pending_fixes`; `CHANGES REQUIRED` with a fix list sets it to the file's path;
  without one the step fails as `judge_rejected`. Resuming that run starts a new round.
- **A fix list must be consumed (`fixes_not_applied`).** `CHANGES REQUIRED` with a fix list sets
  `pending_fixes`, and a pending fix list is a debt: a `judge` step that finds it set (a new
  round) fails as `fixes_not_applied` before it builds a packet, a verdict is only accepted for
  a round that waits (and none waits while fixes are pending), and a run whose steps all
  passed does **not** end `done` while it is set: `drive` escalates it as `fixes_not_applied`
  with an incident that says no `apply_fixes` step applied the fixes. Without this a sheet
  with a judge step and no `apply_fixes` step would end `done` on a verdict that asked for
  changes: a false pass. Only an `apply_fixes` step without `fixes:` clears it (§5, as built).
  `APPROVED` with a `fixes.json` beside it ignores the file and records a `warning` event.
- **Why `fixes` of `apply_fixes` is optional:** the judge's fix list lives in a round folder
  whose name the sheet cannot know, so an `apply_fixes` step without `fixes` applies
  `pending_fixes`, and passes doing nothing when there is none (after an approval). With
  `fixes` it applies that file and leaves `pending_fixes` alone.
- **Handing in a verdict** is `engine.SubmitVerdict` (the CLI's `harness verdict`, later the MCP
  tool `submit_verdict`, §8): it takes the run lock, needs `judge_wait` in the state, checks the
  fix list, and writes `fixes.json` (or removes an older one) and then `verdict.md`. It does not
  resume.
- **`apply_fixes` (as built)** applies a fix list (R9) in a persistent transaction, so that
  a failure puts every file back and a crash is repaired on resume. Order: the list is read
  (`tools.ReadFile`: bounded, no link, one hard link) and parsed; all exact `edit` steps are
  planned in memory (`tools.PlanEdits`: each `old` exactly once in the result of the edits before
  it; a path the guard or the protected list (§7) refuses, a file over `limits.fix_bytes`, or
  an edit that does not fit ends the step as `edit_failed` naming the edit, **before** anything
  is backed up or written); the files of the exact edits and of the `files` of the
  `edit_from_words` steps are resolved once and backed up; the exact edits are written; each
  exact step's own `verify` runs; each `edit_from_words` step runs through the model agent
  (`runEditFromWordsStep`, with its `verify`, id `<apply step>-<fix id>`); the step's own `verify`
  runs; then **one commit of exactly the net-changed files**: every file is read back and
  compared with its original by checksum, and a file whose edits cancel out is not committed;
  when nothing changed at all there is no commit. The message is the list's `commit_message`,
  else the step's, else "Apply the judge's fixes", followed by a blank line and the trailer
  `Harness-Run: <run id> round <n>`. The commit goes through the `commit` kind (`git add --`
  and `git commit` inside the harness, not through the allowlisted argv path where both are
  denied). The commit list is the apply result, not a second resolution of the paths.
- **The fix transaction** (`pkg/engine/fixtxn.go`) lives in `<run>/fixes/round-<n>/` (n is the
  run's judge round; 0700, files 0600): `backup/<i>` holds the original content of every file
  and `txn.json` the phase, the file list (path, mode, SHA-256, backup name), HEAD before the
  commit, the trailer and the net-changed files. The backups are written and fsynced
  (`WriteFileAtomically`) **before** `txn.json` exists, and `txn.json` before the first file is
  written. The folders that hold the new names (`backup/`'s parent, `fixes/`, the run folder)
  are fsynced too, before the first target is written: a synced file is lost after a crash if
  the name of its folder is not on disk. Phases, each written after it was reached:

  ```
  applying -> applied -> verified -> committing (HEAD recorded) -> committed
      \______ any failure: restore every file from backup, verify the restore -> rolled_back
  ```

  A resume that finds the step's transaction in `applying`, `applied` or `verified` restores
  **every** file from its backup (it does not matter which were written, so a file whose rename
  worked but whose directory fsync failed is covered, and so is `foo` -> `foo bar`, which must
  not be applied twice), reads each back to check content and mode, and runs the step from
  the start. In `committing` it first looks for the transaction's commit in the history since
  the HEAD that was recorded (`git log <head>..HEAD`, a commit whose message has the trailer
  line `Harness-Run: <run> round <n>`; not only at HEAD, since a hook, a person or another
  tool may have committed on top): found, and the phase becomes `committed` with that commit.
  If HEAD did not move there is no commit: the resume drops what the interrupted commit left in
  the index (`git reset` of exactly the net-changed files, which `txn.json` recorded before the
  commit started) and restores like above. If HEAD moved and the new history has no such commit
  (a person committed, reset or rebased) the answer is not safe to guess: the step fails as
  `recovery_required`, the files stay as they are and the transaction stays in `committing`; a
  person makes HEAD the recorded one again or the history contain the commit, then resumes. The
  same check runs when the commit step itself fails, before any file is put back: git can
  fail after it moved HEAD (a post-commit hook that times out), and the fix then counts as
  committed (with a `warning` event). `committed` means the step is done: the resume finishes
  it (`pending_fixes`, follow-up) and moves on. `rolled_back` and a transaction of another step
  start afresh (the folder is replaced).
  Tests crash the engine at every stage with `testHooks.afterFixStage`.
- **A rollback that fails latches.** If a file cannot be put back (a backup that does not match
  its checksum, a write error, a restore that reads back differently), the step fails as
  `recovery_required`: `handleFailure` escalates it at once like a judge failure, without
  retry or triage (another try would work on files nobody can vouch for), and also for
  `on_fail: stop`. The incident names `fixes/round-<n>/backup`. The transaction stays in its
  phase, so a `harness resume` after the person repaired the cause tries the restore again. An
  unreadable `txn.json` is `recovery_required` too.
- **What the fix list may do, in short:** change existing, regular, non-linked files inside the
  workspace that are not denied, not under `.git`, not on the protected list; nothing else. It
  can run no command except the `verify` commands the allowlist permits. **The index is not
  the transaction's:** before the backups are made, a target with staged changes fails the step
  (`edit_failed`, nothing applied; the rule of the `commit` kind), so what the commit stages
  and a recovery unstages is the transaction's own and nothing else. Known limit: if a
  target file had uncommitted changes of its own before the fix, the commit holds them too (the
  original is that file as it was).
- **Follow-up runs (`then`).** After the transaction is `committed`, a step with `then: <sheet>`
  starts that sheet as a **new run** (`pkg/engine/followup.go`). Before anything changes, the
  sheet is resolved by the guard and loaded (a sheet that does not load refuses the step, so a
  follow-up that cannot start is not found out after the commit; the resolved path, which may
  come from a capture, is added to the protected paths (§7) before any fix is planned, so a fix
  list cannot rewrite the sheet that runs next), and the sheet validation
  demands the `then` step to be the last one: the run ends with the follow-up. Then: the new
  run folder is created, its id saved in this run's `state.json` (`followup`) and only then
  `Options.StartFollowup` is called (the CLI starts a detached `harness run <sheet> --run-id
  <id> --parent <this run>`, the machinery of `--detach`). A crash in between is repaired on
  resume: the id is there, the folder has no state yet, the follow-up is started, never a
  second folder. The step's pending fix list is cleared only **after** the follow-up is started
  (its id is saved in `state.json` first), and a resume looks at the step's transaction
  **before** it asks whether any fix list is pending: a crash at any point between the commit
  and the follow-up start (`committed`, `followup recorded`, `followup started` in the test
  hook) ends in one follow-up, not in an `apply_fixes` step that passes with "no fix list to
  apply" and skips it. The child's engine writes `parent` into its state and takes the **judge round
  counter** from its parent's state, so `limits.judge_rounds` holds for the whole chain. The
  parent ends `done` with `Outcome.Followup`, which the result line shows
  (`follow-up run <id>`), and `harness status` shows `parent` and `followup`. A `STALE` status
  right after the commit is the expected pre-state of the follow-up run (rule 1 above). A
  detaching `run` whose child ends before the parent looked is a quick run, not a failed start.

## 6. Model calls (R2, R5-R7)

One call = one fresh conversation:

```
system: short role prompt ("You are the executor... answer only by calling finish_step")
user:   step id, title, instruction; previous result line; capped output (<= 40 lines, 4 KB);
        the whole message <= 8 KB
tools:  read_excerpt, edit (edit_from_words only), finish_step, allowlisted MCP tools
```

- Tool loop until `finish_step` is called with valid arguments (JSON schema: `step_id`,
  `decision` enum of the role, `result_line` one line <= 200 chars, `notes` <= 300 chars; no
  control characters, except line breaks in `notes`).
- A text-only reply or an invalid `finish_step` is answered by a **nudge** in the same
  conversation; after `limits.nudges` (2) the call escalates.
- Hard caps stop loops: tool rounds per call (default 12), tool calls per answer (8) and per
  call (24), and a deadline per call (5 min; an `edit_from_words` step's `timeout` when it has
  one). The deadline and a cancel are checked before every tool runs.
- Every tool result is capped like command output.
- **Limits come from the profile (R24, task 3b).** The per-call keys of `[limits]` (R13:
  `nudges`, `tool_rounds`, `output_lines`, `output_bytes`, `tool_calls_per_response`,
  `tool_calls`, `model_call_timeout`) become the defaults of every model profile, and a
  profile overrides them: `[models.<name>]` names a preset (`small`, `medium`, `large`) and
  sets any of these keys, plus `prompt_bytes` and `max_tools`, in that order of precedence
  (profile key, preset, `[limits]`, built-in default). The run-wide keys (`triage`,
  `judge_rounds`, `fixes_per_round`, `fix_bytes`) stay in `[limits]` only. `prompt_bytes`
  defaults to 8192; `"auto"` (used by `medium` and `large`) is the profile's `context` in
  tokens taken as bytes, about a quarter of the window at four bytes a token. A budget at or
  above `context × 4` bytes is refused when the config loads. A step picks a profile with
  `model: <profile>` (it replaces the role's profile for that step's calls); `--profile
  <role>=<profile>` does the same for a run. Roles map to profiles only in `[roles]`. The
  resolved limits go into each `model/*.json`. With `max_tools` set and more tools offered,
  the call is routed: a first call with no tools picks a group, a second gets that group's
  tools only.
- **Planner (R24, task 3b).** A role, off unless `[roles] planner` names a profile. After a
  `CHANGES REQUIRED` verdict without a `fixes.json`, the planner gets the verdict, the packet
  summary and the step list, and drafts a `fixes.json` (R9) through one `finish_step` with the
  draft as an argument. The draft is written to `judge/round-<n>/proposed-fixes.json` and is
  never applied by itself: the user (or the judge) accepts it with `harness verdict <run> fail
  --fixes <that file>` and resumes, and it goes through the same checks as any fix list.
- `read_excerpt` only reads files the step names (resolved inside the workspace, no symlink on
  the way, opened race-free, §7); at most 200 lines. `edit` needs the old text exactly once,
  and `old` and `new` must differ.
- The whole conversation, with token counts and timings, goes to `model/<step>-<n>.json`
  (training data for a later fine-tune of the executor).
- Clients: `api = "ollama"` uses `POST /api/chat` with `tools`, `stream: false`,
  `options.num_ctx`; `api = "openai"` uses `/v1/chat/completions`. Both map to one internal
  message/tool-call type. Tests use a replay client that plays back recorded answers.

### As built: `pkg/model`

- One internal `Message`, `ToolCall` (arguments kept as raw JSON, whatever the wire format) and
  `ToolDef` type, also the on-disk format of `model/*.json` and replay files.
- `Client` has two methods: `Chat(ctx, Request) (Response, error)` and `Describe(ctx) Info`
  (model name, digest and chat template when the server tells; best effort). A `Request` holds
  only messages, tools and sampling options (`temperature`, `seed`); the endpoint, model name
  and context size belong to the `Client`, made from a `Profile`. That is the seam for task 3b:
  a role router hands out Clients per role and no caller changes.
- `Response` carries token counts (prompt, completion) and `Timings` (total as measured by the
  client; load, prompt-eval and eval as the server reports them).
- **Transport (ollama and openai):** one JSON POST per `Chat`, timeout per request (default 10
  min). Only a connection that cannot be made is retried (3 tries, 1 s then 2 s apart; a request the
  server received is never sent twice). Every answer, success or error, is read through a hard
  limit (`model.max_response_bytes`, default 8 MiB); a larger one is an error, and the text
  taken from a structured error is cut to 2 KB. The user and password of an endpoint URL are
  taken out and sent as basic auth, so no error, record or event can show them
  (`model.RedactEndpoint` does the same for anything that prints an endpoint). Errors say what to do: `model not found` names the model
  and the endpoint and says the harness never pulls models; an unreachable server names the
  endpoint. Nothing connects before the first call.
- **Offline guard:** with `HARNESS_OFFLINE=1` in the environment when a transport is made, its
  `do` returns `model.ErrOffline` before building a request. It is one check for both real
  clients; replay never goes through the transport. `make check` exports it. The tests of
  `pkg/model` unset it in `TestMain`, because they drive the real clients against `httptest`
  servers.
- **Ollama:** `POST /api/chat` with `tools`, `stream:false`, `options.num_ctx/temperature/seed`;
  tool results go back as `role:"tool"` with `tool_name`. `Describe` asks `/api/tags` for the
  model's digest and `/api/show` for its chat template, once, after the first answer (the
  template and digest go into `model/*.json` for R22; the chat API itself reports neither).
- **OpenAI-compatible:** `POST /v1/chat/completions`; tool call arguments travel as a JSON
  string and are parsed back into the internal raw JSON; tool results carry `tool_call_id`.
  There is no context-size option, so `model.context` is not sent. `Describe` knows only the name.
- **Replay:** `api = "replay"` with `model.endpoint` naming a JSON file
  `{"responses": [{"message": {...}}, ...]}` (path relative to the config file) answers each
  request with the next recorded response and fails with `ErrReplayExhausted` when they run out.
  The file is read at the first request (never for a dry run), must be a regular file (opened
  with `O_NOFOLLOW|O_NONBLOCK`, so a FIFO is refused at once instead of blocking) and at most 16 MiB. Tests build one with `model.NewReplay` and read back
  the requests it received.

### As built: `pkg/tools`

- `NewFiles` (guard, work dir, the step's named files, line and byte limits) makes the file
  tools. The allowed set is built once: a named file is in it by its path relative to the
  root, unless it is a symlink or behind one (any component), so neither the link's name nor
  the name of its target is allowed. Both tools resolve the path through `pathguard` (inside the
  workspace, not denied), refuse a path with a symlink in it and require it to be in the allowed
  set. The file is then opened with `pathguard.OpenBeneath`, which does not depend on the checks
  still being true (below). A refusal is the tool's answer to the model, not a failure of the
  run.
- `read_excerpt(file, start, lines)`: `start` counts from 1, `lines` is clamped to 200, the
  answer is cut to `limits.output_lines` / `output_bytes` **from the start** (the next part is
  wanted, not the end, unlike command output), and a closing line says `start=N` to read on.
- `edit(file, old, new)` is `ReplaceOnce`, the same code the `edit` step uses: `old` exactly
  once. The parent directory is opened with `openat2`, the file below it; the new content is
  written to a temp file in that directory (`O_EXCL|O_NOFOLLOW`, mode of the original) and
  `renameat`ed over the target, then the directory is fsynced. Before the rename the file is
  opened again and its device, inode, size, mtime and ctime are compared with those seen at
  the read: if it changed, the edit is dropped, and so it is if the context ended (the step timed out) by then:
  the context is checked right before the rename. (What remains is the gap between that check
  and the rename: the edit tool is not a lock.) `openat2` needs Linux 5.6; without it
  (`ENOSYS`) the file tools refuse with a message that says so.
- `PlanEdits` + `EditPlan.Write` are the same write path for a **list** of edits (the
  `apply_fixes` step, §5). Planning reads each file once (at most `limits.fix_bytes`), applies
  its edits in memory in order, each needing its `old` exactly once in the result of the one
  before, and writes nothing; any edit that does not fit gives an error naming it by number.
  `Write` then replaces every file as above, stopping at the first failure (the file changed
  since the plan, the context ended). It does not undo: the caller has the originals in its
  transaction. `ReadWithMode` and `WriteBack` read a file with its permission bits and put a
  backup back over whatever is there (the file may have been changed or deleted; a symlink on
  the way is refused, a symlink at the file itself is replaced).
- **Reads are bounded by the read, not by a look at the size.** Every file an edit changes, and
  every control file read from outside (`tools.ReadFile`: `verdict.md`, `fixes.json`), is read
  with a limit-plus-one read (`readAtMost`) and refused when it is longer: a file that grows
  between a `stat` and the read cannot get past the limit. `limits.fix_bytes` is that limit for
  edited files too, in `edit` steps and the model's `edit` tool. `ReadFile` also requires a
  regular file with exactly one hard link, so a verdict cannot be a second name of a file
  somewhere else; symlinks are refused by `openat2` as before.
- **A rename that worked counts as written.** If the directory fsync after the rename fails,
  the new content is in place but may not survive a crash (`syncError`). `EditPlan.Write`
  reports it as a failure of the write, and the fix transaction restores every file of the
  plan, written or not; the model's `edit` tool answers "edited" with a warning, since telling the model it failed would make it apply the edit a second time.
- **Arguments are strict about what is required, not about what is extra.** `edit` needs
  `file`, `old`, `new` present and strings (`null` or missing is an invalid call); `read_excerpt`
  needs `file`, and `start`/`lines` are integers if given. Unknown fields are ignored, in every
  tool and in `finish_step`.
- `finish_step` has a JSON schema made per step and role (`step_id` fixed to the step,
  `decision` an enum of the role's decisions, `fix_id` an enum of the step's known fixes) and
  `ParseFinish` checks every rule of R7 and returns an error in words for the nudge:
  `result_line` is one line of at most 200 characters, `notes` at most 300, and neither holds
  control characters (`notes` may hold line breaks).

### As built: `pkg/agent`

`Agent.Run(ctx, Call)` is one call = one fresh conversation. The agent decides nothing about the
run: it returns a `Result` (outcome, the valid `finish_step`, counters, tokens, model time,
the record path) and the engine acts on it.

- **Prompt shape:** system = the caller's short role prompt. User = `Step <id>: <title>`, the
  task text, `Result line of the step before: ...` (if any), `Output:` with the capped output,
  and `End by calling finish_step with step_id "<id>".` Tools: `read_excerpt` (and `edit` when
  allowed) if the call names files, always `finish_step`. The title and the result line are
  single-lined and cut to 300 characters, control characters in the output are escaped, and the
  whole message is at most 8 KB: the output gives way first (cut from the start, like any
  capped output, and dropped when less than 256 bytes would fit), then the task as the last
  resort. The header and the closing line always stay.
- **Loop:** each answer is one of: a valid `finish_step` (ends the call, any other call of the
  same answer after it is ignored); tool calls (each is run, its result capped to
  `limits.output_lines` / `output_bytes` with the cut marker, and sent back as a `tool` message,
  an error text for a refused call); an invalid `finish_step` (its error text goes back as the
  tool result); text only. The last two get a user message in the same conversation,
  `Call finish_step for step <id> now: <problem>`, and count as a nudge. The `limits.nudges + 1`-th
  miss ends the call: outcome `no_finish_step` (text only) or `invalid_answer`.
- **Tool rounds and calls:** an answer with tool calls other than `finish_step` is one round.
  The call that would start round `limits.tool_rounds + 1` ends the call with outcome `limit`,
  without running that tool and without counting a nudge. In one answer only the first
  `limits.tool_calls_per_response` calls run, the others are answered with an error; the call
  that would be number `limits.tool_calls + 1` of the whole call ends it with `limit` too.
- **Deadline:** the whole call runs under `limits.model_call_timeout` (the caller may give its
  own, `edit_from_words` gives the step's `timeout`). It ends with outcome `error` and "the
  model call took longer than ...". The context is checked before each tool runs, so a call
  that ended does not start another edit.
- **Errors:** a model that cannot be asked (`pkg/model` error) ends the call with outcome
  `error` and the error is returned; the record is written anyway.
- **Record** `model/<step>-<n>.json` (n counts the step's calls from 1; written whole at the end
  of the call, atomically, mode 0600): step, attempt, role, `model` (api, name, digest, chat template as
  `Describe` reports them), `request` (the tool definitions and sampling options sent with every
  request), `messages` (the whole conversation, system prompt first, tool calls with their
  arguments as JSON), `responses` (usage, timings and done reason of each answer), nudges, tool
  rounds, outcome, the `finish` and total usage. A golden test pins the format.
- **Events** (`events.jsonl`, all with `role`): `model_call` per request (tool call count, tokens,
  ms), `nudge` (number, why), `model_result` per call (outcome, decision, nudges, tool rounds,
  total tokens and model ms, the record file).

### As built: the engine's model calls (`pkg/engine/modelcalls.go`)

`Options.Model` (a `model.Client`) turns the model on: the engine builds an `agent.Agent` from
the config's `[limits]` and `[model]` sampling settings and uses it for triage and
`edit_from_words`. `Options.Triage` still overrides the model-backed triage (tests give fixed
answers with it). Without a model nothing changes: a failed step goes straight to `on_fail`.

- **Triage** (`modelTriager`): one agent call per triage, counted against `limits.triage`
  as before. The task text says, in this order: which attempt this is ("This is the first
  failure; no retry has run yet." when so), retries used and left and the step's `on_fail`, the
  failure type with a one-line meaning (`expect_failed`: the command ran, but its result did
  not match what the sheet expects), what ran, up to five failed checks, the last output line,
  each known fix with its id and what it does (`edit file, replace "a" with "b"`), and three
  decision rules (retry when the failure looks temporary, fix when a known fix names the
  cause, escalate when it cannot tell). What commands printed (what ran, each failed check, the
  last line) is single-lined and cut to 300 characters; the capped output and the result line
  of the last step that passed follow. The model is offered `retry`, `fix` (only with known
  fixes) and `escalate`; the engine maps them: `retry` (only while the step has retries),
  `fix` with a `fix_id` that `finish_step` already checked against the step's `known_fixes`,
  `escalate`; a `done`, which is not offered, would count as escalate. A call that ends without a valid answer (nudges used up,
  tool rounds) is an escalation whose notes say why. A model that cannot be asked (not
  reachable, not found) makes the triage fail, which the engine already turns into an
  escalation with `triage failed: <error>` in the incident: a run whose model is down ends
  at the first failed step, not at the start.
- **`edit_from_words`** (`editfromwords.go`): one agent call with `read_excerpt` and `edit` on
  the files the step names (and no others), the instruction and the anchor in the task text.
  The model's answer is never the result: after a `done` the step's `verify` runs and decides,
  and a sheet without `verify` on such a step does not load (an edit that merely happened is
  not a result). Fails with `edit_failed` when the model answers `escalate`, or when the call
  could not be made or ran out of time (model down, deadline);
  with `no_finish_step` or `invalid_answer` when the nudges ran out, with `limit` for the tool
  round cap. A failed step then goes through retries, triage and `on_fail` like any other; edits
  already made stay in the files (the next attempt, a person or a `known_fixes` entry takes it
  from there). A sheet with such a step and no model is refused by `engine.New`.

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
  triage 1, tool_rounds 12, tool calls 8 per answer / 24 per call, model call timeout 5 min,
  judge_rounds 3, fixes per round 20, fix file 1 MiB, output 40 lines / 4096 bytes (at least 5 / 512), model answers up to 8 MiB,
  judge mode `stop`.
  Unknown keys are errors. `workspace.root` must exist and is stored absolute and
  symlink-free; `cwd` is relative to it (an absolute one inside it is accepted) and must stay
  inside it after symlinks; `deny` entries are made absolute against the root. `judge.command`
  must contain `{packet}` (and may use `{round}`, `{run}`, `{verdict_dir}`, §5); `judge.verdict_dir` may use `{packet}`, `{round}`, `{run}` (an unknown `{name}` in either is an error). An MCP server has exactly one of `command` and `url`. `[git] author`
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
  `GIT_CONFIG_NOSYSTEM=1`, `GIT_NO_LAZY_FETCH=1`, `GIT_TERMINAL_PROMPT=0`, `GIT_PAGER=cat`,
  `core.hooksPath=/dev/null` and `core.fsmonitor=false` (through `GIT_CONFIG_COUNT`, which
  outranks the repository's config, so no hook or monitor the repository names runs on the
  host), and `GIT_EXTERNAL_DIFF` removed. The rest of the repository's own `.git/config` stays
  in effect (a `diff` driver or alias there could run a program): the project and its repository are trusted.
  Deleting is never offered; the harness itself writes only in the run folder and through
  `edit`/`commit`.
- All harness-made writes and reads (edits, excerpts, run folder) must resolve inside
  `workspace.root` (symlinks resolved); `workspace.deny` lists paths that stay forbidden even
  inside it. `pkg/pathguard` does this: relative paths are taken against the root (or a base),
  a path that does not exist yet is checked through its nearest existing parent, a dangling
  symlink and a NUL byte are refused. The caller uses the returned, resolved path, never the
  input. A path is checked and used later, so a symlink swapped in between would be followed.
  Where that matters (the model's file tools, `edit`), `pathguard.OpenBeneath` opens the file
  with `openat2` below a directory fd of the workspace root (`Guard.OpenRoot` opens it once,
  with `O_NOFOLLOW`, and keeps the fd until `Guard.Close`, so a root or ancestor swapped later is
  not followed), with `RESOLVE_BENEATH |
  RESOLVE_NO_SYMLINKS | RESOLVE_NO_MAGICLINKS`: the kernel refuses every link on the way, also
  one swapped in during the call. `Guard.Rel` gives the checked path relative to the root
  (deny list included), `CheckNoSymlinks` refuses a path with a link in it, and a kernel without
  `openat2` (before Linux 5.6) gives `ErrNoOpenat2`; the file tools then refuse. **Known limits:**
  - The workspace root is trusted as it is when a run or resume starts: its fd is bound then,
    so whatever the configured path points to at that moment is the root.
  - The other users of `pathguard` (the run folder, `commit`) still check and use later. That
    race needs **another local process writing in the workspace at the same time**. The model
    can't win it: it has no shell and writes only through the file tools. The sheet's own
    commands can write in the workspace, and what they do is not trusted (see the trust
    statement below). Without the sandbox that race stays open. With it (§14), a plain step's
    container has ended before the harness touches the workspace again, so the only concurrent
    writer is a long job still running, and while it runs the engine only waits (a
    `long_command` step ends before the next step starts) and reads its own run folder, which
    the container doesn't see. Another run in the same workspace would be a second writer, so
    with the sandbox on a **workspace lock** (`harness/workspace.lock`, taken by every run,
    resume and `harness mcp` launch) allows one active run per workspace. The lock alone ends
    with the process, but a long job's container doesn't, so admission also reads
    `harness/active.json` (the ids of every container of this workspace that may still run,
    long jobs and plain attempts alike, written and fsynced before `podman start`, removed
    only after its outcome is saved) and asks podman about each (an inspect that fails is
    treated as still running: fail closed): while one still runs, only a resume of the run that owns it is
    admitted; every other run, resume or `harness mcp` launch is refused with the job named.
- **Protected paths for untrusted edits.** Two sources write files and are not the project's
  owner: a `fixes.json` (from a person, a remote judge, later MCP) and the model's `edit` tool.
  The owner's own `edit` steps are unaffected. Both go through `Guard.RelUntrustedEdit` /
  `CheckUntrustedEdit`, which refuse, on top of the root and the deny list:
  - any path with a `.git` component (hooks and config make git run programs);
  - the workspace's `harness/` folder (runs, state, verdicts, backups; `rundir.HarnessFolder`);
  - the loaded `harness.toml` (`Options.ConfigPath`), the loaded run sheet, the sheets an
    `apply_fixes` `then` names, and the fix lists the sheet names (`fixes:`);
  - every file that matches a glob of `[mcp] sheets` (`Guard.ProtectGlobs`): `harness mcp` runs
    those as trusted sheets, so no run, whatever sheet it executes, may rewrite one. The glob
    is matched when an edit is checked, so a file created later is covered too;
  - the `[sandbox] containerfile` (task 4b): it is built into the image later commands run in.
  The sandbox (§14) enforces the same list at the filesystem for commands: inside a container
  every protected path is mounted read-only and `harness/` is hidden.
  The list is built in one place, `Engine.protectOwnFiles` (`pkg/engine/protect.go`); a name
  that needs a captured value (a `then` such as `${next}`) is added by the `apply_fixes` step
  when it runs, before any fix is planned, and if it cannot be resolved the step fails before it
  touches anything. `Guard.Protect` stores paths resolved (symlinks followed, so an alias of a
  protected file is protected too; a file that does not exist yet can be protected). A fix that could change
  these would change what the harness does next with the project's authority, which is exactly
  what a hostile or wrong fix list must not reach.
- **The model's output is untrusted** (a small local model, possibly steered by hostile command
  output): its answers are checked by `ParseFinish` and the tools, capped (answer size, calls,
  time, prompt size), and everything it or a command wrote is escaped (`capout.Escape`: control,
  format and separator characters become `\uXXXX`) where a person reads it: the CLI's event
  lines and `status`, and incident files (newlines stay in notes and output).
- **Private run data:** the run folder and its subfolders are 0700, every file the harness
  writes in them (state, events, lock, outputs, model records, incidents, job files) 0600: they
  hold whatever commands printed and what the model was told.
- **Known limit:** descendants that leave the process group (`setsid`, daemonizing) are not
  tracked or killed; only cgroups would catch them, and they need system tooling (root or a
  delegated cgroup) that a plain user binary cannot assume.
- **Known limit (until the sandbox, §14):** an allowed command (`make check`, a project
  script) can itself write anywhere. R15 binds what the harness and the model do. **Trust,
  stated once:** the sheet is owner-trusted as instructions (which commands, in which order,
  with which checks); what a command *does* is not, because the files it runs may have been
  changed by a fix list or a model edit, and its output is untrusted text. The sandbox
  (§14) is what enforces that; without it the gap stays.
- The harness never installs software and never pushes.

## 8. MCP (R16)

- **Client (`pkg/mcpclient`, as built):** `[[mcp.servers]]` in `harness.toml` (`name`, `command` +
  `args` + `env` for stdio, or `url` for streamable HTTP), `mcp.call_timeout` (default 1 min).
  Built on the official Go SDK (`github.com/modelcontextprotocol/go-sdk`). A `Manager` per
  engine connects **lazily**: nothing starts until a model call of a step whose `model_tools`
  names a tool of that server. Tools are named `<server>.<tool>` in the sheet exactly (no
  wildcards; the longest configured server name that fits is the server), and the model is offered
  only the ones named, as `<server>__<tool>` (OpenAI-compatible APIs take only `[A-Za-z0-9_-]{1,64}`
  as a function name; every other character becomes `_`). The `Check` at engine creation refuses
  two names of a step that end up the same for the model, and a name over 64 characters; calls
  map back through the tool each offered name was made for, so the dotted name never has to be
  parsed again. `Check` refuses a name whose server is not configured; `Tools` leaves out a name whose
  server cannot be started or does not have the tool and says why, so the call goes on without it.
  - **The catalog is budgeted too:** a server's tool list is read in at most 16 pages and at most
    256 tools are kept; a tool whose name is over 128 bytes or whose input schema is over 16 KiB
    serialized is left out, not cut. A description over 1 KiB is cut (escaped, ending in `...`):
    the server is the owner's choice, and a long description is no reason to lose the tool. Each omission
    is a `warning` event ("MCP tool left out: ..."), told once, when the server is connected; the
    text goes through the same redaction, escaping and cap as every server error (below).
  - **Arguments are checked with a small validator of our own** (`pkg/mcpclient/argcheck.go`),
    not with a JSON Schema library: the tool's input schema comes from the server, and a
    full validator follows `$ref` and the combinators with no depth or step limit, so a few bytes
    of schema can crash it or keep it busy. The check knows `type` (a name or a list),
    `properties`, `required`, `items` (one schema), `enum` and `additionalProperties: false`
    (not applied when the object also has `patternProperties`, which the check cannot see),
    matches keys exactly (`$REF` is just an unknown key) and ignores the rest, `$ref` included:
    the server validates its own input, ours only gives the model a clear error early
    ("arguments.count must be integer, not number"), and a mismatch is the tool's error answer
    with nothing sent. The walk is bounded: depth 32 and 10 000 visited pairs of a schema node
    and a value. **At a bound it fails open**: the arguments go to the server, which says itself
    if it cannot take them; failing closed would refuse a legitimate call because its arguments
    are big. At the catalog the schema must be at most 16 KiB and a JSON object whose `type`, if
    present, is `object`; otherwise the tool is left out.
  - Each call has the `mcp.call_timeout` deadline.
  - The answer is untrusted text: only text content is passed on (anything else is named as
    left out), it is cut to 64 KB, control characters are escaped like command output (`capout.Escape`)
    and the agent caps it to `limits.output_lines`/`output_bytes` like every tool result.
    `limits.tool_calls` and the 8 KB first message bound what a call may take in altogether.
    The answer is only seen in the conversation after the first message, so the 8 KB cap of §6
    does not touch it; the per-result cap and the count of tool calls are its budget.
  - A server that fails, answers with `isError`, times out or dies is a **tool error** for the
    model ("error: ..."), never an error of the run. A dead server is not restarted within the
    run (its calls keep failing); the next run starts fresh.
  - **Errors name the server, not its URL:** an error that comes from a server or its transport
    (a failed connect, a JSON-RPC error, a schema it sent) goes into events, `model/*.json` and
    the model's tool answer only after the configured URL in every form Go prints it (as
    configured, normalized, with the password masked as `user:xxxxx@`, without its query, host
    plus path, the query, the path, the credentials) is replaced by `<url of <server>>`, a
    `*url.Error` is rewritten to its operation and cause, and the text is escaped
    (`capout.Escape`) and cut to 500 characters.
  - **HTTP responses are capped:** the SDK reads response bodies with `io.ReadAll`, so a server
    could send a body as big as memory. The transport gets an `http.Client` whose round tripper
    wraps every response body, error statuses too, in a reader that fails past 8 MiB (like
    `model.max_response_bytes` for the model clients). For a server-sent event stream the limit
    counts per event (a blank line ends one), since a stream may be long and its messages are
    what must be small. That holds only for a 2xx response: the SDK reads any other body whole,
    so an error status gets the total cap whatever its content type says.
  - **A stdio server that stops reading cannot block the run:** the SDK writes a request to the
    child's stdin with no deadline, and a server that stops reading (a large argument fills the
    pipe) would hold the write for good, whatever the context says. So when connecting, listing or
    a call runs into its deadline (or the run's context ends), the harness kills the server's
    process group (`execx.Service.Kill`), which closes the pipes and ends the write, and marks
    the connection dead: later calls to it fail at once as tool errors. An HTTP server needs
    none of this, its requests honour the context.
  - The engine makes one `Manager` (`engine.mcp`), refuses a `model_tools` name that names no
    configured server when it is made (error naming the step), and closes the manager when
    `Run` or `Resume` ends. Triage and `edit_from_words` calls pass the step's tools to the
    agent (`agent.Call.Tools`); an unavailable tool is a `warning` event.
  - Every call is part of `model/<step>-<n>.json` (the tool message with the capped answer)
    and an `mcp_call` event (tool, ok, milliseconds, bytes of the answer before the cap).
  - A stdio server is a child in its own process group (`execx.StartService`, the machinery of
    `execx.Run`): at the end of the run its stdin is closed, then the group gets SIGTERM and
    SIGKILL, so what the server started dies with it. These servers are started from the config,
    which the owner wrote, so they are **not** subject to the step allowlist (`commands.allow`).
- **Server (`pkg/mcpserver`, as built):** `harness mcp` (stdio) offers `run`, `status`, `resume`,
  `report`, `submit_verdict`, `list_runs`, over the workspace of `--workspace` or the config
  found like for any command. Everything the client sends is untrusted: the SDK checks the
  arguments against each tool's schema first, then the tool checks sizes and paths itself.
  - `run(sheet, vars)`: the sheet must match a glob of `[mcp] sheets` (empty list: `run` is
    refused; the owner decides what a caller may start, because a workspace holds files that a
    coordinator or a fix list wrote), and be a regular file of at most 1 MB inside the
    workspace, outside its deny list and outside the harness folder and the static part of
    `judge.verdict_dir` (both sides compared with symlinks resolved, so a link to a folder excludes
    that folder), with no symlink on the way (`pathguard`, the engine's own guard); at
    most 32 variables, each a name the sheet declares in its own `vars:` (a caller only overrides a
    default its author wrote) with a value of at most 256 characters of `[A-Za-z0-9._/:=,+@-]`
    and no leading `-`. They go to the child as `--caller-var`, not `--var`: a `--var` is the
    owner's and is inserted unescaped (also before a command is split and into regexes), a caller
    variable is quoted in regexes like a captured value, and `state.json` keeps which variables
    those are (`literal_vars`) so a resume quotes them too. It starts a
    detached `harness run` (`cli.Env.Launch`, the machinery of `run --detach`, no shell) and
    answers with the run id, folder and log at once. The config is the project's own, never an
    argument, and it is found **once**, when `harness mcp` starts (`cli.Env.Config`, the
    absolute path of the `harness.toml` of the current directory or `--workspace`): every tool
    validates, launches (`--config`) and resumes with that file, because a sheet's own adjacent
    `harness.toml` would otherwise replace it in the child that runs the sheet. If the config is not found
    or does not load when `harness mcp` starts, it exits with that error (`mcpserver.New` fails
    closed) instead of serving and discovering a config later.
  - `status(run_id?)` answers with the `status --json` shape (`cli.StatusView`); the default is
    the latest run. It reads only the last 256 KiB of the journal, like `report`; the number of
    steps comes from `state.json` (`steps`, written when the run starts; a run from before that
    falls back on its `run_start` event, which a long journal may no longer show in the tail). `list_runs(limit?)` lists the newest runs (0 or none: the default 20, at most 100)
    from each run's `state.json` alone, without reading a journal.
  - `resume(run_id)` starts a detached `harness resume` (`cli.Env.LaunchResume`); the engine's
    refusals (finished run, changed sheet or config, a run another process drives) come back as
    the tool's error.
  - `report(run_id?)`: the report of §9, built fresh from the run's state and journal (one
    streaming pass, so a long journal costs no memory), escaped and capped at 16 KB; a longer
    report is answered with its summary block and the path of `report.md`, which has all of it.
  - `submit_verdict(run_id, round, verdict, reasons?, fixes?)`: `round` is the number of the
    judge round the verdict answers (`status` `judge_wait.round`, named in `request.md`); under
    the run lock `engine.SubmitVerdict` compares it with the round the run waits for and refuses
    a mismatch, so a verdict made for an earlier round, or a repeated call, cannot answer a later
    round. `harness verdict --round N` has the same check (optional there). `verdict` is exactly `APPROVED` or
    `CHANGES REQUIRED`; `reasons` at most 4 KB (control characters escaped); `fixes` is the
    text of a `fixes.json`, at most `limits.fix_bytes`, only with `CHANGES REQUIRED`. It calls
    `engine.SubmitVerdict`, the code of `harness verdict`: the fix list is parsed and checked,
    the verdict folder is the one `state.json` recorded for the round (never a client's path)
    and must lie inside the workspace without a link, the run lock is taken (so a run that is
    driven, or a run that waits for no verdict, refuses) and `fixes.json` is written before
    `verdict.md`. Then it starts a detached `harness resume` and answers with the folder and
    log. If only that second step fails, the error says the verdict is written and that the
    `resume` tool continues the run.
  - A harness that is SIGKILLed cannot stop its stdio servers: they are left to end on their own
    when their stdin closes (the pipe's other end goes with the process), which a server that
    follows the protocol does. Only a clean end (the run's end, SIGINT, SIGTERM) kills the group.
  - `harness mcp` (`mcpserver.Serve`, stdio) takes standard output for the protocol, so the
    `cli.Env` it hands the tools prints to standard error; logs already go there. SIGINT and
    SIGTERM end it; so does the client closing stdin. The tests run the built binary through the
    SDK's command transport.
  - A tool that cannot do what was asked answers with an error text (`isError`), not a protocol
    error; run ids go through `rundir.Open`, which refuses anything but a folder of the
    workspace's runs.

## 9. Observability (R10, R11, R14)

`<workspace>/harness/runs/<YYYYMMDD-HHMMSS>/`: `state.json`, `events.jsonl`,
`outputs/<step>-<attempt>.log`, `outputs/<step>-<attempt>.exit` (long jobs), `model/<step>-<n>.json`,
`incidents/`, `judge/`, `report.md`, and `lock` (§5).
`harness status` shows one screen: run id and state (running, waiting on a job with its PID,
age and last status line, escalated, done), the current step, and the counters (retries,
triage calls, nudges, judge round). `harness tail` follows the events; `harness report`
rebuilds `report.md` (below).

### The live smoke test

`make smoke` (`scripts/smoke.sh`, not part of `make check`) needs Ollama at 127.0.0.1:11434. It
copies `examples/hello` and `examples/flaky-project` to a fresh `mktemp -d` folder
`~/.cache/local-harness-work/smoke.XXXXXX` (no override: the trap removes exactly that folder),
runs hello, then `smoke.yaml` of the fake project with `smoke.toml` (model `gpt-oss:20b`): one
failed check, so one triage call, which should answer `finish_step` with the known fix. It prints
the run and its report, and exits non-zero if that run does not end done. The endpoint is the
one in `smoke.toml`, used for the probe too. It fails at once, with a message, if the server
does not answer; it never retries.

### The report (`pkg/report`, R11)

`engine.finish` writes `report.md` after the `run_end` event of every run that ends (done,
escalated, stopped); a failure to write it is a `warning` event, never a different outcome.
`harness report` and the MCP `report` tool build it again, so a run that is still going (or one
that died) has a report too, marked as not ended.

`report.Build` reads `state.json` and streams `events.jsonl` once (`Run.EachEvent`: one line in
memory at a time, a line over 64 KiB or not JSON is skipped and counted, a torn last line is not
read and counted too), so a journal of any size costs the same memory. It takes a context and
looks at it every 256 lines; the MCP tool passes its request context with a 30 s deadline.
`state.json` (4 MiB at most), the sheet (1 MiB) and the journal (64 MiB in total, then the rest is
not read) are read as regular files opened with `O_NOFOLLOW` (`rundir.ReadRegularFile`; a FIFO or a link is refused, not followed). The sheet
path is state-derived, so `BuildForRun` reads the sheet only if `pathguard` finds it inside the
run's workspace without a symlink, and opens it with `OpenBeneath`; otherwise the report has no
failure names and a note says why. It folds the events into a `Report` (the
JSON of `harness report --json`) and `Report.Markdown` renders it. Counting rules:
- A step row is made by `step_start`/`step_end` (known-fix steps too, named
  `<step>-fix-<id>-<n>`, with `fix_of`; the totals of steps reached and passed skip them); its time is the sum of its attempts, its tokens come from the
  `model_result` events of that step (one per model call; `model_call` events only count
  requests). The `model/*.json` records are not read: the events carry the same token counts.
- A failure type row counts the failed `step_end`s with that reason; `retry` and `triage` events
  belong to the reason of the step's last failed attempt; `escalation` and the `run_end` of a
  stopped run name their incident, counted once per file.
- Job time is the sum of `command_end` durations plus `job_start` to `job_end` of long jobs
  (a job still running counts up to now); model time the sum of `model_ms`. Running jobs are
  tracked by step id apart from the step rows, so the jobs of steps beyond the 500 rows count
  too; more than 500 jobs running at once make the report incomplete.
- A `step_start` that repeats the attempt number of the step's running attempt is a resume that
  re-attached to its job, not a new attempt: it is not counted and the step keeps its first
  start time; likewise a second `job_start` of a running job.
- Unattended is `yes` when the journal has no `resume` event, `no` when it has one, and
  `unknown` when the evidence is incomplete and shows none.
- **Incomplete evidence:** lines that were skipped (torn, over-long, not JSON), a journal that
  is missing or empty, an ended run whose journal has no `run_end`, or a journal beyond the
  64 MiB total the report reads (`rundir.EachEvent` stops there; the rest is not read) set
  `Report.Incomplete`. Every count then prints as `≥ N`, and
  the report and the summary block (also the MCP fallback) carry a warning line. A long job
  that has no end in the part read counts only up to the last event read, not to the end of
  the run: its end may be in the part not read.
- **Caps** keep memory and output bounded however long the journal is: 500 step rows, 100
  incident files, 50 verdict rows, 64 failure types. What is beyond is only counted
  (`Report.Omitted`, `+N more` in the report, counts then `≥`); the totals (tokens, calls, time,
  warnings) stay exact. Per-step state exists only for the kept steps. The verdict rows are
  the first 49 and always the latest verdict (the last row, replaced as later verdicts come),
  and a verdict of a round that has a row replaces it, so an old approval never stands for the
  end of a long judge loop. The summary block, which is the MCP answer when the report is too
  long, has a "not listed" line with what was left out, next to the "incomplete evidence" line.
- The sheet's `report.failure_names` come from the sheet in `state.json` (see above). Only that
  one field is decoded (a minimal YAML struct): the sheet is not validated and its variables
  are not expanded, so a sheet that `run` would refuse still gives its names. At most 64
  names, each cut to 80 characters; more than 64 give no names and a note. **Known limit:**
  the YAML decoder's own cost is not bounded below the 1 MiB read (a wide mapping with many
  duplicate keys costs it quadratic time). Accepted because the sheet is owner-trusted input:
  fix lists and model edits cannot write it (protected paths, §7), and the report reads only
  a sheet inside the workspace.
- **Escaping:** every text that came from a command, a model, a verdict, an MCP result or a
  sheet (the notes that name a sheet file or quote an error included) is shown in a Markdown **code span**, after `capout.OneLine` (escaped, one line, 80
  characters). In a span a `#`, a link, HTML or emphasis is plain text, so no value can make
  a heading, a link, HTML or another table cell. The characters that could end the span or
  the cell are replaced by look-alikes first: a backtick by `'`, `|` by `¦`, `\` by `＼`. A
  code span was chosen over backslash-escaping each Markdown character: report.md stays
  readable in a terminal, and the rule is one function. JSON output escapes every non-ASCII
  character that is not printable (format and bidi controls, separators) as `\uXXXX`
  (`cli.writeJSON`).
- **Saving:** `harness report` takes the run's lock first, without waiting, and builds and
  writes `report.md` under it, so a run that ends meanwhile cannot be overwritten by an older
  report; if a live run holds the lock, the report is built, printed marked "live, not saved"
  (and a line on stderr) and not written. The engine's write at the end of a run is under its
  own lock.
- `report.Summarizer` is the seam for the optional model-written summary (R2): an interface
  nothing implements and nothing calls yet.

Details fixed in `pkg/rundir`:
- Run id = `YYYYMMDD-HHMMSS`, with `-2`, `-3` when taken in the same second. `Create` makes
  `outputs/`, `model/`, `incidents/` and `judge/` (all 0700, the files in them 0600); `Create` and `Open` go through pathguard
  (workspace root and deny list) and refuse when `harness/`, `harness/runs/` or the run folder
  is a symlink, not a directory, outside the root or denied; `List` sorts by length, then name (so `-10`
  follows `-2`); `Latest` is the last of it.
- `Open` makes a run made before runs were private private too: it sets the folder and its
  subfolders to 0700 and the files to 0600, through fds opened with `O_NOFOLLOW`, so a link in
  the folder is skipped, not followed. A file with more than one hard link is left alone, since
  its other names may lie outside the run; a name that vanishes between the listing and the open (a live run renames its temporary files) is skipped.
- **Writes stay inside the run folder:** `rundir.Create` runs every deny-list, containment and
  symlink check on `harness/runs` **before** it creates a folder, so a refused workspace is
  left untouched. `CheckIn` (used for every attempt file and incident) looks at each folder
  from the workspace root down to the file's folder with `Lstat` and refuses a symlink on the
  way, not only a path that leaves the folder lexically. New files of an attempt are created
  with `O_CREATE|O_EXCL|O_NOFOLLOW` (`rundir.CreateFile`: an existing file or link is an
  error, never overwritten or followed); `events.jsonl` and `lock` are opened with
  `O_NOFOLLOW`; the temp-file-and-rename writes replace a link instead of following it.
- `state.json` is written through a temp file in the same folder, fsynced, renamed, and the
  folder fsynced. Fields: `run_id`, `sheet_path`, `sheet_hash` (SHA-256 of the sheet file),
  `status` (`running`, `waiting_job`, `escalated`, `stopped`, `done`, `failed`), `step` (index)
  and `step_id`, `vars` (effective variables), `config_hash`, `counters` (by step id:
  `attempts`, `retries`, `triage_calls`), `captured`,
  `job` (the `execx.Job` fields plus `phase` (`launching`, `started`, `releasing`, `running`), `step_id`, `attempt`,
  `log_path`, `exit_path`, `go_path`, `baseline_id`, and `abort`/`abort_detail` once the engine
  decided to stop it; only while a job is running), `parent`, `followup`, `judge_round`
  (rounds started), `judge_wait` (`step_id`, `round`, `dir`, `verdict_dir`: set while a verdict is awaited),
  `pending_fixes` (the fix list the next `apply_fixes` applies; a run cannot end `done` while it is
  set),
  `started_at`, `ended_at`, `version` (harness build).
- `events.jsonl`: one flat JSON object per line, fsynced after each append, with `time`
  (RFC 3339, UTC), `type`, `step` and `attempt` where they apply, and the event's own fields.
  Types: `run_start`, `step_start`, `command`, `command_end`, `job_start`, `job_status`,
  `job_end`, `expect`, `step_end`, `retry`, `triage`, `escalation`, `resume`, `run_end`, plus
  `fixes_applied` (an `apply_fixes` step committed its files: `edits` = steps, `files`, `commit`), `warning` (something legal and probably unintended, such as an ignored fix list or the restore of an unfinished transaction), `judge_round` and `verdict` (a judge
  round started, and how it was decided), `job_launch` (before a job's wrapper starts), `job_abandoned` (`phase`, `pid`, `killed`) and
  `journal_repaired` (`dropped_bytes`); the fields each carries are listed in section 5
  (Events).
- **Torn journal line:** a crash in the middle of an append can leave a last line without its
  newline. `ReadEvents` skips it; the engine, under the lock and before its first append,
  truncates the file to the last newline and writes `journal_repaired` with the dropped bytes.
- Every file name that comes from a sheet (step ids, fix ids) is checked when the path is made:
  `outputs/<name>` and `incidents/<name>` must be direct children of their folder
  (`Run.CheckIn`), on top of the id format check at load.
- The lock is `flock(LOCK_EX|LOCK_NB)` on `<run>/lock`, held until `Unlock` or the end of the
  process; the error for a second locker is `run <id> is locked by another harness process`.
- Output files of one attempt: `outputs/<step>-<attempt>.log` (and `.exit` and `.exit.go` for
  jobs).
  Incidents: `incidents/<nn>-<step>.md`, `nn` counting the run's incidents.

Failure types in the report are the escalation reasons the harness knows (`expect_failed`,
`stale_or_not_fresh`, `no_finish_step`, `invalid_answer`, `timeout`, `killed` (job ended
without an exit file), `limit`, `check_failed`, `refused`, `capture_failed`, `edit_failed`,
`commit_failed`, `job_failed`, `status_unreliable`, `awaiting_verdict`, `judge_failed`,
`judge_rejected`, `judge_rounds_exhausted`, `fixes_not_applied`, `recovery_required`; `runsheet.FailureTypes` is the
authoritative list).
A sheet may map them to its own names (for example F1-F6 of [requirements.md](requirements.md) §3) with
`report.failure_names`.

CLI flags beyond the spec: `--model NAME` overrides `[model] name` for one run (A/B tests),
`--var k=v` sets a run sheet variable.

### CLI (`cmd/harness`, `pkg/cli`, R14)

User documentation: `docs/usage.md` (quickstart, commands, exit codes, run folder),
`docs/runsheet.md`, `docs/config.md`; `pkg/runsheet` and `pkg/config` have a test that every
field of their types appears in the doc, and `examples/hello` is run by an end-to-end test.

`examples/flaky-project` is the fake project of the failures F1-F6 (requirements §3; `reset.sh`
makes its state files `job.id`, `job.done` and `check.state`, which are not tracked, so the
folder is copied and reset before use; `packet.sh` and `judge.sh` are deliberate copies of those
of `examples/judge`, so that each example runs alone): a runner
script that leaves a stale `STATUS done` behind, a check that says FAIL under 400 lines and a
claim of "all steps done", a job that dies without a new status, a job that outlives the harness,
a replay model that stops early or looks in the wrong folder, and a judge with a fix list. Each
sheet is one scenario and says in its header what the harness does; `cmd/harness/e2e_flaky_test.go`
runs them with the replay model and asserts both the outcome (escalated, never a false `done`)
and the numbers in `report.md`. Sheets that must not call the model use `no-triage.toml`
(`limits.triage = 0`): triage is asked after every failed step, and the replay answers are a
sequence, so a sheet that is not about triage must not consume them.

`cmd/harness/main.go` only declares the Kong commands and flags; every command is a method of
`cli.Env` (global `--workspace`, stdout for human output, stderr for warnings and logs), so
tests call it directly and the end-to-end tests run the built binary
(`cmd/harness/e2e_test.go`). Commands return an exit code and an error; an error is exit 1.

- **Config lookup** (`harness run`): `--config`, else `harness.toml` in the current directory,
  next to the sheet, or in `--workspace`, the first that exists. `--workspace` replaces
  `workspace.root` (`config.LoadWithWorkspace`); without any config file the commands that only
  read runs use it as the workspace. `-v` turns on zerolog debug output on stderr (console
  format; `--log-json` for JSON).
- **`run`**: loads config and sheet (`--var k=v` overrides the sheet's vars), applies `--model`
  to `model.name` (stored in the config the run hashes), makes the model client from `[model]`
  (`model.New`; it connects to nothing, so a down server shows at the first model call, not at
  the start), prints warnings on stderr, makes the run folder, builds the engine and runs it. A
  start that fails in `engine.New` (for example a sheet with a kind the engine cannot run yet:
  `kind report is not supported yet`) removes the empty run folder again. `resume` makes the
  client the same way. The event printer words `triage`, `model_call`, `nudge` and
  `model_result`.
- **`--dry-run`** calls `engine.Plan` (variables expanded, captured values shown as `${name}`)
  and prints per step the commands, `expect`, `timeout`/`retries`/`on_fail` (and `poll`/`settle`),
  then the warnings. A `model:` line names the configured model, API and endpoint, whether
  triage is on and which steps are `edit_from_words`; a dry run does not connect to it. It creates no run folder and exits 1 if the allowlist would refuse a command
  of the sheet. Warning: a `commit` step while the config has no `[git] author`
  (`config.Git.DefaultAuthor`), because commits then use `harness <harness@localhost>`.
- **Live output:** `drive` prints `run <id>` and `folder <path>`, then an event printer follows
  `events.jsonl` (every 200 ms, complete lines only, `FormatEvent` makes the lines) while the
  engine works in the same process; the file is the single source of what is shown, so `tail`
  prints the same lines. After 30 s without a new event while a long job is awaited it prints a
  `waiting for the job (pid, running for ...)` line. The last line is
  `result: <status>, exit code N, took T[, reason R][, incident P][, report P]`, and for
  anything but `done` a hint to resume.
- **`--detach`**: the parent loads and checks everything (config, sheet, `engine.New`), makes the
  run folder, and starts `harness run <sheet> --config <abs> --run-id <id> ...` of the same
  binary in a new session (`Setsid`) with stdout and stderr in `<run>/harness-<n>.log` (the first free n, created exclusively, so a relaunch of a run that died before it wrote its state is not refused for its log) and stdin on
  /dev/null. The child opens that folder (the hidden `--run-id`), takes the lock and drives the
  run like a foreground run; its log is what `run` would have printed. The parent waits (at most
  10 s) until the child has written `state.json`, prints `run`, `folder`, `log` and a
  `harness tail -f <id>` hint and exits 0; if the child ends first, the parent exits 1 with the
  log. A detached run is never cancelled by the terminal; stop it with `kill <pid>` of the
  `harness run` process (SIGTERM; it leaves the run resumable).
  The same machinery starts `harness resume <id> --detach` (`Env.LaunchResume`; the parent
  makes the refusals itself before it starts a child: `engine.CheckResume` (finished, sheet,
  config, variables, cursor) and a probe of the run lock; a run that has a state gives no sign
  of a start, so the caller confirms it with `status`, and the parent only waits one second for
  a crash: a child that ends then with 0, 2, 3 or 4 had a quick run, any other end is "exited
  early, see <log>", not a refusal), and `Env.Launch`
  is `run --detach` for callers that need the id and the log path instead of text (the MCP
  server, §8). `Env.Executable` names the binary to start (tests only).
- **`resume <run-id> [--config F] [--model NAME]`**: opens the run in the workspace of the
  config, loads the sheet from the `sheet_path` stored in `state.json` (the CLI stores the
  absolute path) with the stored `vars`, and calls `engine.Resume`, showing only the events the
  resume makes. Refusals come from the engine and are printed as they are: a finished run, a
  changed sheet, a changed config (so `--model` must be the one the run started with), a run
  another process drives (`locked by another harness process`). A run interrupted during a
  `long_command` is resumed after the job ended: the engine reads the exit file and judges the
  job (acceptance test `TestInterruptedRunLeavesTheJobAndResumeJudgesIt`).
- **`status [<run-id>] [--json]`** (`BuildStatus`, `RenderStatus`): reads `state.json` and
  `events.jsonl` and writes one screen: run id and folder, sheet, status, the current step
  (`index/total`, id, kind from `step_start`, attempt), for a long job its PID (alive by
  `execx.Alive`), age, phase and the last status line, the summed counters, time, and the newest
  incident with its reason. It also asks `Run.Locked()` whether a harness process holds the lock:
  a `running` or `waiting_job` run that nobody drives says so and names `harness resume`. A run
  without `state.json` (a detached run that is still starting) is `starting`. `--json` prints the
  same `StatusView`; its field names are an interface (documented in `docs/usage.md`). No id
  means the latest run.
- **`tail [<run-id>] [-f]`**: prints every event with the same printer `run` uses. With `-f` it
  keeps polling until `run_end` has been printed or SIGINT/SIGTERM arrives (exit 0); an
  interrupted run has no `run_end`, so `tail -f` of it waits until Ctrl-C.
- **`runs`**: id, status, sheet file, start and duration, newest first (`rundir.List`).
- **Signals:** the first SIGINT or SIGTERM cancels the engine's context. The state stays as
  written, so a waiting job keeps `waiting_job` and the job (own session) goes on; the CLI
  prints `interrupted: ... harness resume <id>` and exits **4**. A new code, because 2 and 3
  mean "the run ended and says why", while an interrupted run has not ended (section 13).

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
preset = "medium"                   # R24: small | medium | large; keys below override it
max_tools = 6                       # more tools offered -> the call is routed (pick a group first)
# prompt_bytes = "auto"             # context tokens taken as bytes; or a number (default 8192)
# Any per-call [limits] key overrides too: nudges, tool_rounds, output_lines, output_bytes,
# tool_calls_per_response, tool_calls, model_call_timeout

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
the trained base, a dataset skewed towards one decision, and fast-moving ROCm versions. The
eval gate is what protects against all of them: an adapter that doesn't measurably help is
never promoted.

## 13. Exit codes

`0` done, `1` error (bad sheet, config, internal), `2` step failed with `on_fail: stop`,
`3` escalated (waits for a person or a verdict), `4` interrupted by SIGINT/SIGTERM (the run is
not finished and `harness resume` continues it; chosen in task 2b because no other code says
"not ended"). `--dry-run` exits 0, or 1 if a command would be refused.

## 14. Sandbox (R23, planned)

Today the safety of commands rests on argv allowlists and deny lists (§7), process groups and
`openat2` for the harness's own file access. That leaves known limits: a process that calls
`setsid` escapes the group, a "no network" rule is a list of denied programs, and a path check
can lose a race against another writer. A container closes them. **Decision (marco,
2026-12-20):** commands run in containers of rootless podman, from an image the project
chooses, never on the host root; the kernel-feature design below stays as the fallback for
machines without a container runtime.

### Why images, not the host root

A container that shares the host root would hand every command the whole host's tools, and
podman can't do it cleanly anyway (`--rootfs /` needs a writable `/run/.containerenv`; an
overlay over `/` is refused; both *checked* 2026-12-20). An image makes the toolbox explicit:
what a step can run is what the image holds, the same on every machine, and pinned by image id.
Where a project needs something on the host (a large toolchain, a data set), it lists the
path as a **read-only mount**, a bridge that is visible in the config.

### This machine (checked 2026-12-20)

podman 6.1.4, rootless, cgroup v2 (`cpu memory pids` delegated to the user's service
manager), `pasta` for user-mode networking. Other containers run here (a model server):
the harness must never touch them.

### Containers: one per attempt

Every attempt of every step runs in a **container of its own**, plain commands included.
Starting one costs about the same as an exec into a running container (0.15-0.27 s against
0.18 s with rootless podman here, *checked* 2026-12-20), and a shared work container would
leave holes the per-attempt container doesn't have (found by the design review, with probes):
a killed `podman exec` client leaves its process running, a `setsid` escapee would live on
and change the workspace under later steps, a resume would inherit a crashed run's
processes, and per-step limits and OOM reports would not apply.

```mermaid
sequenceDiagram
    participant E as engine
    participant S as state.json
    participant P as podman
    participant C as container (podman-init as PID 1)
    E->>S: phase launching: name, owner id, step, attempt
    E->>P: create (pinned image id, mounts, flags, labels, k8s-file log under the run folder)
    E->>S: phase started: full container id
    E->>P: init (the runtime creates the container and its cgroup; no process runs yet)
    E->>E: read memory.max, pids.max, cpu.max of its cgroup: all as requested, or stop here
    E->>S: phase releasing
    E->>P: start
    P->>C: init starts the argv (no shell)
    E->>S: phase running
    C-->>P: command exits; init exits; every process left in the container dies
    E->>P: inspect: ExitCode, FinishedAt, OOMKilled
    E->>S: outcome saved (exit code, end time, oom)
    E->>P: rm by full id
```

- **Phases** map onto the long-job handshake (§5): `launching` (name and owner id saved, no
  container yet or one in `Created` state), `started` (full id saved), `releasing` (about to
  start), `running`. On resume: no container, or one still in `Created`, never ran: remove it
  (by id) and abandon the attempt as today; `running` or `exited` follow the existing
  `releasing`/`running` rules; a container that is gone, or was reset by a reboot (created or
  configured again), is `killed`. A crash in `launching` can leave a container whose id was
  never saved: resume looks it up by its exact name, removes it only if its `harness.owner`
  label is this run's owner id **and** it is still `Created` (it never ran), by the id just
  found; anything else with that name is left alone and the attempt stops with an incident. The end time for the timeout ruling is `State.FinishedAt`.
- **Plain and long steps differ only in waiting:** a plain step waits for the exit (with its
  timeout); a long job is left running and waited on by the same `podman inspect` (PID file
  and exit file are replaced by the container's state). A long job's container outlives the
  harness; its status command runs in a container of its own, from the job's image.
- **A watcher per long job:** the log and disk limits must hold while the harness is down, so
  each long job gets `harness _watch <id>`, outside the container, run as a **transient
  systemd user service** (`systemd-run --user --unit harness-watch-<owner>-<step>-<n>
  --property Restart=always --property RestartSec=5 --property StartLimitIntervalSec=0`):
  the user's service manager restarts it whenever it dies, without a limit, so the unit
  never stays failed and a watcher is back within seconds even while no harness runs; without a reachable user manager the job doesn't start
  (fail closed, `sandbox_unavailable`). It is started **before** the container: the
  engine waits for the watcher's ready file (fsynced, with its PID) and only then runs
  `podman start`; no ready file in time removes the container and fails the attempt. The
  watcher polls the log's size and the workspace's free space every few seconds, stops the
  container by its id when a limit is crossed and writes why into the run folder, and exits
  when the container has ended (a clean exit, which `Restart=always` doesn't restart because
  the watcher then removes its own unit with `systemctl --user stop`). The waiting engine and
  every resume also check the unit is active and start it again if not. A resume
  also checks the log size first.
- **Stop and timeout:** save the abort intent, `podman stop -t 10 <id>` (SIGTERM to the init,
  which forwards it; SIGKILL after 10 s), inspect, save the outcome, then remove. Evidence is
  always saved before `rm`.
- **Output:** conmon, outside the container, writes the k8s-file log to
  `outputs/<step>-<n>.log`; the run folder is never mounted. **No `max-size`:** conmon cuts
  an over-long log silently, keeping only the end with nothing that marks the cut
  (*checked*: 200 lines with `max-size=2k` left lines 185-199, every record complete), so a
  check like "no FAIL line" could pass on output whose failures were dropped. The harness
  enforces `log_max` (default 64 MiB) itself: it watches the file's size while it waits and
  stops the attempt when it grows past the limit, ending it as `resource_limit` with the log
  marked incomplete. The 0700 run folder keeps conmon's 0640 log private; the harness sets it
  to 0600 after the attempt. The log's lines carry a timestamp, the stream and a partial flag;
  the harness decodes them with bounds: a line is joined from partial records up to 64 KiB
  and cut there, and reading stops at the log budget. A cut or over-budget log is incomplete
  evidence: `expect` fails rather than passing on part of the output.

### Mounts and environment

- The workspace at the same path as on the host, read-write (paths in logs and edits match).
- On top, **read-only**: every `.git` in the workspace, nested repositories included, and the
  pinned repository's git dir (hooks and config make the harness's own git run programs on
  the host; a `.git` file of a worktree is followed and its git dir and common dir mounted
  read-only too),
  the loaded `harness.toml`, the sheets, the fix lists, the `containerfile`, every protected
  path of §7. **Identity, not only the mount:** a read-only file mount doesn't stop a
  command from renaming the folder around it and putting another file at the same path, so
  at run start the harness records device and inode of every protected path and of each
  folder on the way to it in `harness/identities.json` (hidden from containers, kept across
  runs), and checks them after every attempt, before `commit`, and **first thing** at every
  run start, resume and `harness mcp` launch, under the workspace lock, so a crash between a
  swap and its detection doesn't let a later run use the swapped file; a change
  stops the run as a protected-path violation and **locks the workspace**: the harness
  writes `harness/violation` (what changed, which run), and while it exists `harness mcp`
  refuses to run any sheet and every `harness run` asks the owner to check the files and
  clear it with `harness sandbox clear-violation`. So a swapped sheet can't be picked up by a
  later run. `[mcp] sheets` globs must have a static folder
  prefix (`sheets/*.yaml`, not `*.yaml` or `**/x.yaml`) when the sandbox is on, and those
  folders are mounted read-only, so a command can't create a file that `harness mcp` would
  later run as trusted. A protected path that doesn't exist yet (a `then` sheet named by a capture)
  can't be bind-mounted: its parent folder is mounted read-only when it lies outside the
  folders steps write, and otherwise the name is checked after every attempt, and a file
  created there stops the run as a protected-path violation. `harness/` is **hidden** under an empty read-only tmpfs, so no command reads
  another run's state, outputs or model records. A protected file with more than one hard
  link is refused at run start (a link elsewhere in the workspace would be a writable alias), and
  so is any file below a protected or hidden folder (`.git`, `harness/`, the deny folders, the
  sheet folders): the harness walks them (never following symlinks) and fails closed past
  200 000 entries; the exception is a file without write bits below the `objects/` folder of
  the pinned repository (or its common dir) whose every hard link (its link count) is a name
  found below such `objects/` folders. A name anywhere else, in the workspace or outside it
  (the container's user owns the file and could `chmod` that name and overwrite the shared
  inode), is refused with both paths named, so a repository cloned from a local path needs
  `git clone --no-hardlinks` while the sandbox is on;
  new hard links across mounts fail with `EXDEV`.
- The harness's own git calls on the host also run with `core.hooksPath=/dev/null`,
  `core.fsmonitor=false` and without the system and global config (§7), as a second line.
  With the sandbox on they are also **pinned to the repository found at run start**:
  `GIT_DIR` and `GIT_WORK_TREE` name what `.git` was then (stored in `state.json`,
  `sandbox.repository`), `GIT_CEILING_DIRECTORIES` is the workspace's parent, and a run that
  found no repository gets `GIT_DIR=/dev/null`. A command that plants a `.git` later (whose
  config names a signing program, say) is never found; `commit` refuses with a protected-path
  violation when one exists that the run did not start with.
  What stays in effect is the repository's own `.git/config`, read-only inside; but
  `.gitattributes` files in the tree are writable and select drivers that config defines.
  So before `commit` the harness refuses to run git when the repository config defines
  `filter.*.clean|smudge|process`, `diff.*.textconv`, `diff.*.command`, `merge.*.driver` or
  an `include.path`/`includeIf` that points into the workspace, unless the config lists them
  in `[sandbox] git_drivers` (owner-approved, e.g. git-lfs).
- Each `[sandbox] mounts` entry read-only; each device with `--device`. Both are validated
  when the config loads: a mount may not lie inside the workspace or contain it, and at every
  attempt (`Tree.CheckMount`) each mount must exist, be no symlink and lie behind none, and
  overlap neither form of the workspace path (the configured one and the one with every
  symlink resolved), else the step fails as `sandbox_unavailable`; a device is a
  clean path below `/dev` without `:` or `..`, an image reference does not start with `-` and
  an image id is 64 hex digits (it ends up in argv of podman calls). `[sandbox]` is part of
  the config hash, so a resume after a change of it is refused like any config change.
- **Deny paths** (`workspace.deny`, §7) are hidden inside the workspace mount as well: each
  path and each glob, expanded at run start, gets an empty read-only tmpfs over it (a
  folder) or `/dev/null` (a file). A denied file with more than one hard link is refused at
  run start, since its other name would show the same content. A deny-glob match that a command creates later is visible
  only to commands, which made it; the harness's own file access keeps refusing it.
- `/tmp`, `$HOME`, `XDG_CACHE_HOME` and `TMPDIR`: the container's own size-limited `/tmp`
  (below), never the host's tmpfs; `keep-id` would otherwise point `$HOME` at a path that
  doesn't exist on a read-only root.
- Nothing else of the host: no `$HOME`, no `/run/user/<uid>`, no podman socket. **Unix
  sockets:** a read-only mount does not stop `connect()`, so the workspace and every listed
  mount are walked once at run start and a socket file in them stops the run with
  `sandbox_unavailable` (naming it); the walk has a cap (`socket_walk_max`, default 200 000
  entries), and a tree beyond it fails closed with a message to list its big folders in
  `[sandbox] skip_walk` (folders the owner vouches for, such as `node_modules`; listed
  next to the other waivers in every report); a socket a host process creates there later is outside
  the threat model (the owner's own processes).

### Flags, limits, network

- `--init` (podman-init as PID 1: reaps, forwards signals; when the command exits it exits,
  and the kernel ends everything left), `--userns keep-id`, `--cap-drop all`,
  `--security-opt no-new-privileges`, `--read-only` root with `--tmpfs /run`, `--pull never`,
  `--entrypoint ''` (the argv runs as given, whatever ENTRYPOINT the image declares, instead of
  being passed to it as arguments) and `--http-proxy=false` (podman otherwise copies the host's
  `http_proxy` and friends, whose URLs can carry credentials, into the container; a project
  that needs a proxy sets it in the step's command line or its image).
- `--memory`, `--pids-limit`, `--cpus` per attempt, from the step or `[sandbox]`, so a step's
  own limits apply and `OOMKilled` is that step's: `resource_limit`. Every requested control
  must be in effect **before the command runs**: `podman init` has the runtime create the
  container and its cgroup without starting the process; the harness reads the cgroup files
  (`memory.max`, `pids.max`, `cpu.max` under the cgroup path `podman inspect` reports) and
  only then starts it. A value that doesn't hold removes the container (by id) and stops the
  step with `sandbox_unavailable`; the configuration of a created container alone doesn't
  prove the runtime applied it.
- **Disk:** the private `/tmp` is a `tmpfs` inside the container (`--tmpfs /tmp:size=<tmp_max>`,
  default 1 GiB); its pages count against the container's memory limit, not the host's
  `/tmp`. The writable workspace can't get a quota under rootless podman, so the harness
  watches the free space of its filesystem while an attempt runs and stops it as
  `resource_limit` when free space drops below `disk_min_free` (default 10 GiB) or the
  workspace's filesystem use grew by more than `disk_max` (default 20 GiB) during the
  attempt; both approximate, and stated as such. **Accepted limit:** without a quota, a fast
  writer can pass the threshold by what it writes between two polls; a hard bound needs a
  filesystem the owner sets up with a quota (a project-quota XFS or a size-limited volume for
  the workspace), which the docs describe but the harness can't create. `--group-add keep-groups` only when devices are listed.
- **Network:** `none` by default. `pasta`: user-mode networking that reaches the LAN, the
  internet and host services bound to non-loopback addresses, but not the host's
  `127.0.0.1` (*checked*: 127.0.0.1, 169.254.1.2 and the gateway closed for a server bound to
  loopback). `host`: the host network including loopback, so the model server; a boundary
  waiver, reported in the events and the report.

### Ownership: only our containers

- Each run gets a random **owner id** (`state.json`). Containers are named
  `harness-<owner id>-<step>-<n>` and labelled `harness.owner=<owner id>` and
  `harness.workspace=<hash of the workspace path>`.
- The harness stops and removes containers **only by the full container id recorded in this
  workspace's `state.json`**. Labels and names only narrow a listing: an image can carry any
  label (image labels are copied into its containers; *checked*), so a label is never proof.
- `harness sandbox clean` removes containers of this workspace's runs whose state says they
  ended and whose run lock is free, again by recorded id.

### Images

- **Base image:** `images/base/Containerfile` in this repo: a small distribution image with
  a shell, coreutils, `git` and `ca-certificates`. `harness sandbox build` builds it and tags
  it `localhost/harness-base:<content hash>` and `:latest`. The user runs that once (it
  downloads the distribution image); a run never pulls or builds.
- **Project image:** `[sandbox] image` names any local image, or `[sandbox] containerfile`
  (a protected path) is built by `harness sandbox build` into
  `localhost/harness-<name>:<content hash>` and `:latest`. A step can set `image:`.
- **Pinned:** at run start every image a sheet uses is resolved to its **image id**;
  containers are created from that id, never from the tag, and with `--pull never`. The ids
  go into `state.json` and the report; a resume creates new attempts from the same ids and
  checks that a container it re-attaches to has the recorded image. A missing image is
  `sandbox_unavailable` with the build command to run.

### What stays outside

The harness itself, its git commands (with the settings above), the model's file tools
(`openat2`), and conmon. The harness talks to podman through the `podman` command (argv, no
shell, output capped); no API socket is opened.

### Rollout and the escape hatch

- `harness sandbox check` lists: podman found and rootless, cgroup v2 with `cpu memory pids`
  delegated, `pasta`, the configured images and their ids, and what each step would get;
  `harness run --dry-run` shows the container of each step.
- **Default on, fail closed:** a missing runtime, image or control stops the step with
  `sandbox_unavailable` and what to do. `[sandbox] mode = "off"` turns it off for all steps,
  a step's `sandbox: off` for one; either is reported in every run's events and summary.
- Tests that need podman skip with a clear message where it is missing; they use a tiny test
  image built from the repo and never pull from a registry.

### Config

```toml
[sandbox]
mode = "on"                 # on | off   (a step may set `sandbox: off`)
backend = "podman"          # podman | native (the fallback below, when built)
image = "localhost/harness-base:latest"   # or:
# containerfile = "Containerfile.harness" # built by `harness sandbox build`; protected
network = "none"            # none | pasta | host (a step may set its own)
tmp_max = "1G"              # the container's own /tmp (tmpfs, counts against memory_max)
disk_min_free = "10G"       # stop an attempt when the workspace's filesystem gets this full
disk_max = "20G"            # or when it grew this much during one attempt
git_drivers = []            # owner-approved git filters/drivers, e.g. ["lfs"]
mounts = []                 # read-only host paths, e.g. ["/opt/toolchain"]
devices = []                # e.g. ["/dev/dri", "/dev/kfd"] for GPU jobs
memory_max = "8G"
pids_max = 512
cpus = 4
log_max = "64M"             # log size per attempt, enforced by the harness (not conmon)
socket_walk_max = 200000    # entries walked for unix sockets at run start
skip_walk = []              # folders the socket walk skips, e.g. ["node_modules"]
```

A step may set `image`, `network`, `devices`, `memory_max`, `pids_max` and `cpus` for itself.

### As built: part 1 (`pkg/sandbox`, task 4b)

Part 1 of three covers plain `command` steps (task 4b stays open). **Not built yet:** long jobs and their status
commands in containers, the watcher, the disk watch, the socket walk, the identity file and
`harness/violation`, the git driver check, `harness run --dry-run`; `mode` therefore defaults
to `off`.

- **`Client`** (`podman.go`) wraps the `podman` command: argv only, each output stream capped at
  1 MiB, behind a `Runner` interface so unit tests use a fake. `Stop`, `Remove` and `Wait`
  refuse anything but a 64-digit container id.
- **`Lifecycle.Run`** (`attempt.go`) is the sequence of the diagram above. Every phase is saved
  through a callback before the step it names (`launching`, `started` with the full id,
  `releasing`, `running`, `ended` with the outcome); a test hook after each save ends `Run` as a
  crash would. After `podman init` the harness takes the cgroup of the container's init from
  `/proc/<pid>/cgroup` (the `State.CgroupPath` field `podman inspect` has in other versions is
  not there in 6.1.4) and requires `memory.max` (the kernel rounds down to a page), `pids.max`
  and `cpu.max` (`<cpus x 100000> 100000`) to be what was asked, else the container is removed
  and the step fails as `sandbox_unavailable`. Waiting is `podman wait <id>` in a goroutine
  beside the step's timer, the log-size ticker (`log_max`) and the context; a timeout, a
  log over `log_max` or a cancelled context save the abort intent, run `podman stop --time 10
  <id>`, wait for the end, then inspect, save the outcome, `chmod 0600` the log and remove the
  container by id. OOM is `State.OOMKilled` of the inspect. Four rules keep the evidence:
  the timeout counts from the `StartedAt` that `podman inspect` reports (one inspect after
  start), and whether a command timed out is decided by its `FinishedAt` against that deadline,
  not by whether the timer or `podman wait` was seen first; the size of the raw log is checked
  once more after the command ended (it can end between two polls), over `log_max` is
  `resource_limit`; a container is never removed without its outcome saved, and when the
  inspect after the end fails, the container is asked to stop (by its recorded id) all the
  same, since it may still run, and it and its record stay; the run stops as
  `sandbox_unconfirmed` (a resume stops and removes it by id and runs the step again); a
  `podman create` that fails keeps the `launching` record until a lookup by the exact name
  finds nothing or removes an unstarted container with this run's owner label (cancellation
  can come after the container was made). Three more, from the second review: a record is
  only marked `ended` (and taken off `active.json`, which admission reads) when `podman
  inspect` reports `exited` or `stopped`; after a failed wait or stop the harness stops once
  more and inspects again, and if the container may still run it stays recorded and the run
  stops at once as `sandbox_unconfirmed` (stopped whatever `on_fail` says, with no retry,
  triage or fix, and an incident that names the container and `harness resume`, which
  reconciles the container first). A failed `podman start` may have started the command (a
  timeout, a cancelled call): the container is inspected, and only one confirmed `created`
  or `initialized` and never started is discarded; any other is stopped, its outcome saved and
  then removed, one that cannot be inspected is kept. And when the inspect after `start` fails,
  the timeout counts from the time taken just before `podman start`, never from a fresh start.
  Every podman call but `wait` has a deadline (`Client.CallTimeout`, 60 s; `stop` its grace
  period plus half of that); one that hangs is an error of its phase and is treated as such (the
  inspect afterwards, the container kept tracked when its end is not confirmed). The step's
  deadline is armed before `podman start` too (the call and the inspect after it are cut off at
  it), so a hung runtime call cannot hold enforcement off.
- **`Lifecycle.Abandon`** is the resume of a crashed attempt: by the recorded id it stops (if
  running) and removes whatever is there, or finds nothing. A crash in `launching` has no id:
  the container is looked up by its exact name and removed only when its `harness.owner`
  label is this run's owner and it is still `created`; anything else with that name is left
  alone and the error says so. Plain steps are not continued after a crash: the step starts
  a new attempt (a new name, a new log).
- **`DecodeLog`** (`logdecode.go`) turns the conmon log into the plain text that `expect`,
  capping, incidents and the model see: records are `<time> <stream> <P|F> <text>`, `P`
  records are joined into their line until an `F`, a line is kept to 64 KiB (the rest is
  dropped up to its end), the budget (`log_max`) counts the raw bytes read, so the scan of a
  record that never ends is bounded too and decoding stops at the record that passes it, and a
  malformed or over-long record is skipped. Each of these marks the result incomplete, with the first
  reason; so does a log the harness stopped for passing `log_max`. The engine rewrites
  `outputs/<step>-<n>.log` with the plain text (mode 0600) and fails the step's check on an
  incomplete one.
- **`Plan.CreateArgs`** (`plan.go`) builds the `podman create` argv: `--pull never`, name and
  the labels `harness.owner` and `harness.workspace` (tests add `harness.test=1`), `--init`,
  `--userns keep-id`, `--cap-drop all`, `--security-opt no-new-privileges`, `--read-only`,
  `--tmpfs /run`, `--entrypoint ''`, `--http-proxy=false`, `--tmpfs /tmp:rw,exec,mode=1777,size=<tmp_max>` (`exec` because build tools
  run what they build there), `--memory` with an equal `--memory-swap` (no swap), `--pids-limit`,
  `--cpus`, `--network`, `HOME`, `XDG_CACHE_HOME` and `TMPDIR` set to `/tmp`, the k8s-file log
  at the attempt's `outputs/<step>-<n>.log` (no `max-size`), the working directory, and, only
  with devices, `--device` each and `--group-add keep-groups`. Mounts use `--mount`, not `-v`
  (a colon in a path would break `-v`); a path with a comma, a quote or a newline is refused
  because `--mount`'s syntax cannot carry it. The image is the id pinned at run start.
- **Mounts** (`engine/sandbox.go`, `containerPaths`): the workspace read-write at its own path;
  read-only over it, when they exist and lie inside it: every `.git` below the workspace root
  (`sandbox.FindGitDirs`, a walk that does not follow symlinks and fails closed past 1 000 000
  entries; a `.git` file also mounts the git dir it names and that one's common dir) and the
  git dir and common dir of the repository pinned at the start, the config, the
  sheet, the fix lists and `then` sheets the sheet names, the `[sandbox] containerfile`, the
  files that match `[mcp] sheets` and their static folders; `[sandbox] mounts` read-only at
  their own paths; the workspace's `harness/` folder and the deny paths (globs expanded at the
  start of every attempt) hidden by an empty read-only tmpfs (folders) or `/dev/null` (files).
  The tmpfs mount says `notmpcopyup`: without it podman copies the folder's content into the
  tmpfs, which would show exactly what is meant to be hidden (found by a failing probe, see
  the learning log). Podman follows a symlink used as a bind source, so every mount path is
  resolved (`sandbox.Tree`) against the workspace's real root: a path that is a symlink or lies
  behind one, or reaches the workspace through one, stops the run with `sandbox_unavailable`,
  and the resolved path is both source and destination (a workspace configured through a link
  is mounted at its real path; deny entries are resolved the same way). A protected or hidden
  file with more than one hard link stops the run at its start; so does a file with one below
  a protected or hidden folder (`CheckLinksBelow`, bounded at 200 000 entries, past which the
  run is refused; read-only files below the pinned repository's `objects/` are exempt while all their links are there). Not built yet: the identity file and `harness/violation`, protected paths that do
  not exist yet, the socket walk; a repository whose top lies above `workspace.root` is not
  visible in the container at all.
- **The engine's git** (`engine/sandbox.go`, `gitPin`): see §14 mounts; every host process the
  engine starts (not only git) gets the pin in its environment, so a `make` that calls git
  uses the pinned repository too.
- **The engine** (`engine/sandbox.go`): a run with `mode = "on"` resolves every image its
  command steps use (and those of their `known_fixes`) to an id at its start, gets a random
  owner id, and writes both to `state.json` (`sandbox.owner`, `sandbox.images`,
  `sandbox.container` for the attempt in flight) and into a `sandbox` event; a missing podman
  or image ends the start with `sandbox_unavailable` and the build command, before any state
  is written. Waivers are events (`sandbox_waiver`: `sandbox_off` for a step, `network_host`).
  Each `command` step attempt then runs `Lifecycle.Run`; the event `container` records its id,
  exit code and OOM flag, and `command_end` carries `resource_limit`. The conmon log is
  rewritten as plain text by `DecodeLog`. Memory over the limit and a log over `log_max` end
  the step as `resource_limit`; a container or limit that cannot be had as `sandbox_unavailable`.
  Verify commands, packet commands and status commands still run on the host (they are not
  `command` steps).
- **Admission** (`engine/admission.go`, `rundir/workspace.go`): with `mode = "on"` every `run`
  and `resume` takes `harness/workspace.lock` (an flock, released when the process ends) first
  and holds it until it returns, so one run at a time uses containers in a workspace;
  `harness mcp`'s launch and a detached resume probe the lock and refuse early, with the
  reason, instead of leaving a child to fail. `harness/active.json` lists `{run, id}` of every
  container that may still run: added (fsynced) before `podman start`, removed after the
  outcome is saved or the container is removed. A starting run asks podman about every entry
  of another run: gone or stopped entries are dropped, a running one refuses the start, and
  an inspect that fails refuses it too (fail closed). `apply_fixes` `then` lets go of the lock
  before it starts the follow-up run, which takes it for itself (the starter waits for the
  follow-up's `state.json`), and takes it again if the start failed (if another run took the workspace in the gap, the error says so and this run stops). `harness sandbox clean`
  takes the lock and clears the entries it removes.
- **Resume** of a plain attempt: `Resume` first reconciles, before it checks the sheet, the
  config or anything that could refuse: it stops and removes the container the state records
  and any other container the active list names for this run (event `container_abandoned`),
  so a refused resume never leaves one running. The next step start then runs as a new attempt.
  A step start still calls `Lifecycle.Abandon` for a leftover of its own run. `harness resume`
  (and the detached and MCP resumes) refuses things before `Resume` is reached (a finished run,
  a sheet that cannot be read or changed, a config change), so the command line calls
  `Engine.ReconcileContainers` first, with an engine that has no sheet: the same locks and the
  same reconcile, nothing else. What the run's state records decides whether it reconciles, not
  the current `[sandbox] mode`: a run that used containers is cleaned up even when it is
  resumed after the sandbox was turned off (the resume is then refused for the config change).
- **CLI and image** (`pkg/cli/sandbox.go`, `images/`): `harness sandbox check` reads `podman
  info` (version, rootless, cgroup version, controllers, pasta), resolves the configured
  images and prints a per-step table; `build` writes the shipped `images/base/Containerfile`
  (embedded in the binary by `images/embed.go`) to a folder under the user's cache and runs
  `podman build -t <repo>:<content hash> -t <repo>:latest`, or builds `[sandbox]
  containerfile` with its folder as the context; `clean` goes through the runs of the
  workspace, skips a run whose lock is held, and for the others calls `Lifecycle.Abandon` on
  the container the state records and clears the record. The base image is Alpine 3.22 with
  bash, coreutils, git and CA certificates.
- **`pkg/sandbox/sandboxtest`** builds the test image `localhost/harness-test:<hash>` from a
  Containerfile in the package, `FROM` an image already present locally (`alpine` or
  `busybox`; with `--pull=never`, so nothing is ever downloaded), and removes the containers a
  test recorded by id. Tests label their containers `harness.test=1` and skip without podman
  or a local base image.

### Fallback: the native backend (kernel features, no container runtime)

Designed and reviewed before the decision for images; built only if a machine without a
container runtime needs it. It gives the same guarantees with the host's root read-only
instead of an image.

#### What this machine class offers (checked 2026-12-20 on a Linux 6.18 desktop)

| Feature | Status | Use |
|---|---|---|
| unprivileged user namespaces | *checked*: `unshare -Urmn --pid` works as a normal user | mount, PID, network, IPC, UTS namespaces per job |
| recursive read-only (`mount_setattr` with `AT_RECURSIVE`, Linux 5.12+) | *checked* by the design review: a plain `remount,bind,ro /` is **not** recursive and leaves `/home` writable | read-only host |
| cgroup v2 delegated by systemd | *checked*: `cpu memory pids` delegated to the user's service manager; the terminal's own scope holds processes, so controllers can't be enabled there (the "no internal processes" rule) | limits and `cgroup.kill`, through a transient user unit |
| overlayfs in a user namespace | *expected* (module present; unprivileged since Linux 5.11; on ZFS it needs ZFS 2.2+ and `userxattr`) | copy-on-write workspace (option) |
| seccomp filters | *checked*: compiled in | block syscalls (later) |
| Landlock | compiled in but *not active* (not in the LSM list) | optional extra layer once the boot command line enables it |
| distributions that block unprivileged user namespaces (e.g. Ubuntu 24.04 through AppArmor, also its CI runners) | *expected* | `harness sandbox check` says so; tests skip cleanly there |

#### Process tree of a sandboxed command

```mermaid
sequenceDiagram
    participant E as engine
    participant J as supervisor<br/>(harness _job, or a waiting<br/>_sandbox parent for plain steps)
    participant SD as systemd --user
    participant S as harness _sandbox<br/>(PID 1 in new namespaces)
    participant C as command
    E->>J: start; it waits for the go file (handshake as today), host PID recorded
    E->>SD: StartTransientUnit harness-<run>-<step>-<n>.scope<br/>with PIDs=[supervisor], Delegate=yes
    E->>E: in the scope's cgroup: move the supervisor to supervisor/,<br/>create payload/ with memory.max, pids.max, cpu.weight
    E->>J: go file
    J->>S: clone into payload/ (CLONE_INTO_CGROUP),<br/>NEWUSER|NEWNS|NEWPID|NEWNET|NEWIPC|NEWUTS,<br/>uid 0 inside mapped to the user, setgroups deny
    S->>S: build the view (below), bring lo up,<br/>nested user ns back to the user's uid (drops all caps),<br/>no_new_privs (+ seccomp, Landlock if active)
    S->>C: fork + exec argv (S stays PID 1: forwards signals, reaps, exits with C's status)
    C-->>J: exit code → J writes the exit file (outside the sandbox)
    E->>SD: on stop/timeout: cgroup.kill on payload/ only, J records the end, then the unit stops
```

A plain command (not detached) has the same tree, with a waiting `_sandbox` parent as the
supervisor instead of `_job`; the engine reads its output and exit status as today.

- **Why a supervisor first:** systemd refuses to create a scope without a process in it
  ("Scope has no PIDs"; *expected*, from systemd's scope code, to be confirmed when built),
  so the scope is created around the already started, still waiting supervisor. The go-file
  handshake (§5) already provides that wait.
- **Two leaf cgroups:** the kernel's "no internal processes" rule needs the supervisor in a
  leaf of its own (`supervisor/`); the limits and `cgroup.kill` apply to `payload/` only, so a
  stop or timeout kills the job but not the supervisor, which still writes the exit file.

- **Nesting `_job` → `_sandbox` → command:** the `_job` wrapper stays on the host, so the
  recorded PID is a host PID, the go-file handshake and the exit file work as before, and the
  job can't touch them: inside the sandbox the workspace's `harness/` folder is read-only
  (the run folder hidden), so a job can't rewrite `state.json`, go files or exit files.
- **Capabilities:** the shim needs `CAP_SYS_ADMIN` in its user namespace to mount, but a
  1:1 uid map would lose it at `execve`. So `_sandbox` starts with uid 0 inside (mapped to the
  user's uid, `setgroups` set to `deny` before the gid map), builds the view, then enters a
  nested user namespace that maps back to the user's real uid with no capabilities (as
  bubblewrap does), and only then forks the command. The user's supplementary groups (e.g.
  `video`, `render`) still count for access checks, so bound GPU devices work.
- **PID 1:** `_sandbox` stays PID 1 of the new PID namespace as a small init: it forwards
  SIGTERM/SIGINT/SIGHUP to the command, reaps every child, and exits with the command's status
  (signal deaths as 128+n). When it exits the kernel kills everything left in the namespace.

#### The filesystem view

1. Bind `/` recursively into a new root and make it read-only with
   `mount_setattr(AT_RECURSIVE, MOUNT_ATTR_RDONLY)`. It only adds flags, so the mount flags the
   kernel locks in a user namespace (`nosuid`, `nodev`, `noexec`) stay as they are.
2. The workspace read-write (bind), or an overlay with its upper layer under the run folder.
3. The workspace's `harness/` read-only, the run folder of this run hidden.
4. A fresh `/dev`: `null`, `zero`, `full`, `random`, `urandom`, `tty`, a new `pts`, plus the
   configured devices (e.g. `/dev/dri`, `/dev/kfd`); a fresh `/dev/shm` and `mqueue`.
5. A new `/proc` (the PID namespace's); `/sys` read-only (GPU runtimes read it).
6. `/tmp` and `/var/tmp`: a private folder under the user's cache (never the host's tmpfs);
   `XDG_CACHE_HOME` and `TMPDIR` point there, because `$HOME` is read-only and tools want a
   cache.
7. **Hidden:** `/run/user/<uid>` (session bus, the systemd user manager — `systemd-run --user`
   would escape the sandbox —, agent sockets), the docker/podman sockets, and every deny path:
   an existing directory gets an empty read-only tmpfs over it, an existing file `/dev/null`.
   Deny entries that are globs are expanded when the sandbox starts; paths that don't exist
   are left alone (and can't be created: everything outside the workspace is read-only).
   Sockets a job really needs are listed in `allow_sockets` and bound back in.
8. Read-only bind mounts don't stop `connect()` on a unix socket; that's why sockets are hidden,
   not just made read-only.

#### Network

A fresh network namespace has only `lo`; the shim brings it up. So `network = "none"` means
no network **including the host's loopback**: a local model server on `127.0.0.1` is not
reachable from a command (the model is called by the harness itself, outside, so that's
fine). A step that needs the network sets `network: host` (the event says so).

#### cgroups through systemd

The harness usually runs inside a terminal's scope that already holds processes, where the
kernel forbids enabling controllers (and an ssh session's scope isn't delegated at all).
So every attempt gets a **transient systemd user unit** (`StartTransientUnit` over the user
bus: a scope with `Delegate=yes`, created around the waiting supervisor's PID); inside it the
harness makes the leaves `supervisor/` and `payload/`, sets the limits on `payload/`, and the
shim is started directly into `payload/` with `CLONE_INTO_CGROUP` (Go: `SysProcAttr.UseCgroupFD`). The unit
belongs to the user's service manager, not to the terminal, so closing the terminal doesn't
kill a detached job. `state.json` stores the unit name and the absolute cgroup path; a
resume from any other cgroup re-attaches through that path (`payload/cgroup.procs` not empty = still
running). Stop and timeout write `cgroup.kill` of `payload/` (catches `setsid` escapees);
the supervisor records the end and exits, and the empty scope ends. A step over `memory.max` ends with `resource_limit` (from `memory.events`). Without a
reachable user manager (some ssh sessions, containers) the cgroup part is unavailable: fail
closed, or `cgroups = "off"` explicitly.

#### What stays outside

The harness's own git commands (commit), the model's file tools (already `openat2`), and the
`_job` wrapper. Status commands of a long job run in a sandbox of their own with the same view.

#### Rollout and the escape hatch

- `harness sandbox check` (a doctor command) lists every feature, whether it works here, and
  what the config would do; `harness run --dry-run` shows the sandbox of each step.
- **Default on, fail closed:** a missing feature stops the step with `sandbox_unavailable`
  and the feature's name. `[sandbox] mode = "off"` turns it off for all steps, a step's
  `sandbox: off` for one step; either is reported in every run's events and summary.
- Tests that need user namespaces skip with a clear message where the system blocks them.

#### Config

```toml
[sandbox]
mode = "on"                 # on | off   (a step may set `sandbox: off`)
workspace = "bind"          # bind | overlay
network = "none"            # none | host (a step may set its own)
tmp = "~/.cache/harness/tmp"
devices = []                # e.g. ["/dev/dri", "/dev/kfd"] for GPU jobs
read_write = []             # extra writable paths (outside the workspace)
hide = []                   # extra hidden paths (deny paths and /run/user/<uid> always are)
allow_sockets = []          # unix sockets bound back in, e.g. an agent socket
cgroups = "on"              # on | off
memory_max = "8G"
pids_max = 512
cpu_weight = 100
```
