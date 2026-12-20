# Learning log

Decisions, experiments and lessons while building the harness, newest first. Each entry: date,
what, why, and (for experiments) what we saw. Claims are *checked* (seen, with how) or
*expected* (not yet seen).

## 2026-12-20: the sandbox becomes a container image

- **Decision** (marco): commands run in rootless podman containers from an image the project
  chooses, not on the host root; a project can supply its own image (or a Containerfile)
  to add its tools. The kernel-feature design written earlier the same day stays as the
  fallback.
- **Why images:** podman can't share the host root cleanly (`--rootfs /` needs a writable
  `/run/.containerenv`, an overlay over `/` is refused; *checked*), and an image makes the
  toolbox explicit and the same on every machine. Host paths a project needs are read-only
  mounts listed in the config: a visible bridge, not an implicit one.
- **Split, first draft and revision:** the first draft shared one work container per run for
  plain commands (exec assumed cheaper than a start) and gave long jobs their own. The design
  review probed it and found a killed `podman exec` client leaves its process running,
  `setsid` escapees outlive the command, a resume inherits a crashed run's processes, and
  per-step limits can't apply. Measured: a container start 0.15-0.27 s, an exec 0.18 s
  (*checked*). So every attempt gets its own container; the static build for an exec entry
  is not needed any more.
- **Also from the reviews:** the writable workspace held `.git`, whose hooks the harness's
  own host-side `git commit` would run, so `.git` and all protected paths are read-only
  inside; a read-only `harness/` still showed run files, so it is hidden; image labels are
  copied into containers, so a label never proves a container is ours: only recorded ids do.
- **Expected, not yet seen:** whether conmon's k8s-file log with `max-size` is enough for the
  long-job `expect` checks (they read the whole log), `--memory` and `OOMKilled` under this
  rootless setup, and `keep-groups` with GPU devices.

## 2026-12-20: local means any size (R24)

- **Why** (marco): the plans read as if the harness were only for 3B-7B models, because the live
  smoke tests used qwen2.5:7b for speed. The default is gpt-oss:20b, qwen2.5:14b runs here too,
  and the harness is meant for much larger local models where a machine can run them.
- **What changed:** the limits tuned in tasks 3a-5 (8 KB prompt, 8 / 24 tool calls, 12 rounds)
  become the defaults of a model profile; the user adjusts every profile in `harness.toml`, from
  presets (`small`, `medium`, `large`) overridden key by key, per run with `--profile` and per
  step. Large local profiles may fill the `judge` and a new `planner` role, so a run can stay
  local end to end. A tool router (pick a group, then that group's tools) is only for profiles
  that set `max_tools`.
- **What stays:** the engine owns the process at every size. That was never only about weak
  models: deterministic steps are cheaper, repeatable and survive a crash.
- **Expected, not yet seen:** a local coordinator over `harness mcp` only works with large
  models; with a 20B model it should stay a person or Claude.

## 2026-12-20: a sandbox from kernel features

- **Why** (marco): instead of more path checks, give commands a semi-containerised work
  directory: namespaces, cgroups, a private filesystem view. Every known limit written down
  during the security reviews of tasks 1b, 2a and 3a (`setsid` escapees, network rules that
  are only argv lists, races against another writer) has the same root: the command runs in the
  user's full environment.
- **Checked on the machine:** unprivileged user namespaces work, systemd delegates `cpu`,
  `memory` and `pids` to the user's cgroup, overlayfs and seccomp are built, Landlock is built
  but not active. So a sandbox needs no root and nothing installed: the binary re-execs itself
  as a shim in new namespaces, like the `_job` wrapper.
- **Bind, not overlay, by default:** an overlay would let the harness review every write before
  it lands, but long jobs can write gigabytes into the workspace; overlay is an option per
  config.
- **What the design review (Opus) caught before any code:** a plain read-only remount of `/`
  is not recursive (it left `/home` writable in a test); a 1:1 uid map loses the capability
  to mount at `execve`, so the shim needs uid 0 inside and a nested namespace back; read-only
  mounts don't stop `connect()` on unix sockets, and the session bus lets `systemd-run --user`
  start a process outside any sandbox, so `/run/user/<uid>` is hidden; the command must not
  be PID 1 of its namespace (signals, zombies); a `_job` wrapper inside the sandbox could
  rewrite its own state, so it stays outside; and the terminal's cgroup scope can't have
  controllers enabled, so the cgroups come from transient systemd user units. Its second pass
  caught that systemd won't create an empty scope: the supervisor starts first and waits (the
  go-file handshake again), the scope is built around it, and the job goes into a `payload/`
  leaf so a kill spares the supervisor that writes the exit file.

## 2026-12-19: the CLI (task 2b)

- **The journal is the display.** `run` does not print from inside the engine: it follows
  `events.jsonl`, the same file `tail` reads. So the live output, `tail` and a later look at an
  old run show the same lines, the engine needs no output code, and a detached run needs no
  second code path. Cost: up to 200 ms delay, and the waiting notice (a job awaited, nothing
  new for 30 s) has to be made by the printer from `state.json`, because the engine writes a
  `job_status` event only every `poll` (default 5 min).
- **An interrupted run gets its own exit code (4).** Ctrl-C during a long job must not look like
  a failed step (2) or an escalation (3): nothing ended, the job still runs and `resume`
  re-attaches. The signal only cancels the engine's context; the state was already saved before
  every side effect, so the CLI adds nothing but the hint.
- **Detach is a second `run`, not a fork.** Go cannot fork, so `--detach` re-executes the binary
  in its own session (as `StartJob` does for `_job`) with a hidden `--run-id`. The parent makes
  the run folder first, so it can print the id and the child needs no way to report it back; the
  parent waits for `state.json` so `status` right after `run --detach` always finds the run.
  The child's output is what the foreground run would print, in `harness.log`.
- **Docs that tests can break.** `docs/runsheet.md` and `docs/config.md` are checked by tests
  that walk the Go structs (`yaml`/`toml` tags) and fail when a field or kind is not in the
  doc; `examples/hello` is run by an end-to-end test on the built binary. A field added without
  documentation, or an example that stops working, now fails `make check`.
- **`--model` is part of the config the run hashes.** Setting it changes `config_hash`, so a
  `resume` must be given the same `--model`; otherwise the engine says the config changed.
  Accepted for now (nothing uses the model before task 3a); a stored override would need a
  state field.
- **Dry run needs the same checks as a run.** It builds the engine (so an unsupported kind or a
  bad allowlist is an error) and only skips the run folder; a command the allowlist would
  refuse makes it exit 1, since that run can only fail.

## 2026-12-19: module path follows the repository

- The module is now `github.com/gentoomaniac/harness`, the name of the repository on both
  remotes, so `go install github.com/gentoomaniac/harness/cmd/harness@latest` works. Done
  right after the engine branch merged, so no open branch had to be rebased over a rename of
  every import.

## 2026-12-19: core data packages (task 1a)

- **Variables need two passes.** A captured value (`capture`) only exists at run time, but an
  unknown `${name}` should fail at load, not hours into a run. So a sheet is checked once at
  load with a placeholder for captured names (a name captured by a *later* step is still
  unknown), and each step is resolved again with real values when the engine reaches it.
- **`$` is also a regex anchor.** Only `${` starts a variable and `$$` is a literal `$`; any other
  `$` stays, so `'^OK$'` needs no escaping.
- **One reflection walk instead of per-field substitution.** `Step.Resolve` copies the step and
  replaces variables in every string field, including nested `verify`, `known_fixes` and
  `checks`. A new field is covered without touching the substitution code.
- **Per-line matching.** `contains`, `fail` and `capture` use `(?m)`, so `^\S+ +FAIL` finds one
  FAIL line in a status block; `last_line` and `done` look at one line only.
- **Quote what the program said, not what the author wrote.** A captured value (a version like
  `1.2(rc)`) inserted into a regex would change its meaning, so captures are `QuoteMeta`d in
  regex fields. `vars:` and `--var` stay plain: the author may mean them as regex.
- **A field the kind ignores is an error**, e.g. an `expect` on an `edit` would never be checked.

## 2026-12-19: specialised models with LoRA

- **Why** (marco): local models on consumer hardware stay small, so the way to make them better
  at a job is to specialise them. The harness is well placed for that: it already records every
  model call with an outcome it checked itself, so it can export **verified** examples only,
  which is the expensive part of fine-tuning elsewhere.
- **Fallbacks teach.** When a role falls back to Claude (R21) and the step then passes, that
  answer is a gold example for the local model: the external model distils into the adapter
  over time, and the fallback is needed less.
- **The gate is the point.** Research (design §12) left the serving path for Qwen and gpt-oss
  adapters in Ollama unconfirmed and gpt-oss training on 16 GB unproven. Rather than bet on one
  stack, training and serving are config commands, and an adapter is only promoted after a
  replay of held-out calls shows it beats its base. *Expected:* the first useful target is a
  triage adapter on qwen2.5:7b.
- **What the design review caught:** "verified only" alone biases the data towards successes,
  so a model would never learn to escalate; labels now come from what the outcome proved, with
  a minimum per class. A 5-point gain on 50-100 calls is noise, so promotion needs a paired
  comparison with a confidence bound. Teacher answers from external models are opt-in, because
  provider terms may restrict training on outputs. And replay scores one call in its recorded
  context, which is not the same as a better multi-step run: the real proof stays the run
  metrics (R11) after deployment.

## 2026-12-19: people use it too

- **A chat agent, a web UI and a VS Code extension** (marco), with Claude Code as the
  usability bar (R17-R20). This widens the first spec, which kept the model out of open-ended
  sessions on purpose. The design keeps the reason in view: a chat session uses the same tool
  loop and guards as a run's model call, people answer permission prompts instead of the model
  deciding, the harness compacts the conversation before the small context fills, and results
  shown to the person come from real files and exit codes, not from the model's words.
- **One API for all front ends.** `harness serve` is the only way the web UI and the extension
  reach the harness, and it follows the same `events.jsonl` files the CLI writes, so there is
  one source of truth and a restart loses nothing.
- **Order:** after the core (model calls, judge, MCP, reports), so the UI shows real behaviour
  from the start.
- **Model roles** (marco): critical work can move to an external model, e.g. Claude for
  context compaction. Each kind of model work is a role mapped to a profile or a fallback chain
  (local first, Claude second). Compaction is the first candidate: a small model's bad summary
  silently corrupts every later turn, while the call itself is small and rare, so an external
  model there costs little and protects a lot.
- **What the design review caught** (Sonnet): a localhost server with a browser UI needs more
  than a token (Host and Origin checks against DNS rebinding, a one-time code exchanged for an
  HttpOnly cookie, because `EventSource` can't send headers); permissions must be bound to a
  request id and a file hash and survive a restart; interrupt was missing although it's the
  first thing a Claude Code user reaches for; a VS Code webview can't call the server itself,
  so the extension host does.

## 2026-12-19: public and generic

- **No project names in the repo.** The repo is public on GitHub, so it names no project that
  uses it. The requirements moved from the first project's own spec into
  [requirements.md](requirements.md), told in generic terms; machine-local rules (paths of
  those projects) live in a git-ignored `AGENTS.local.md`. Commits made before this change
  still mention the first project; `main`'s history isn't rewritten.
- **CI checked nothing for formatting.** The template's `go get mvdan.cc/gofumpt` no longer
  installs a binary, so `gofumpt -l .` failed with no output and the step passed. CI now
  installs gofumpt and runs `make check`. *expected, from reading the workflow; the old run
  logs weren't inspected.*

## 2026-12-19: projects own their sheets

- **Projects write their own run sheets and `harness.toml`** (marco). This repo ships the
  binary, user docs and generic examples, nothing project-specific. Good for the generic goal: the
  first real user writes sheets only from our docs, which tests whether the docs are enough.

## 2026-12-19: who runs what

- **We build, projects run it.** marco: this repo writes the tooling; the session of the
  project that uses it runs it on its jobs (and can run test jobs when we ask). So delivery is an installed binary
  (`make install` → `~/bin/harness`) plus run sheets and docs, and real-model tests are
  requests to that project, not runs from here. A side effect *(expected)*: only one session puts load
  on the shared GPU at a time.
- **Models on hand** *(checked 2026-12-19, `GET /v1/models` on `127.0.0.1:11434`)*: Ollama
  0.35.0 in podman `local-llm` serves `gpt-oss:20b`, `qwen2.5:14b`, `qwen2.5:7b-instruct` and
  `llama3.1`. `qwen3-coder:30b` from the spec is not pulled. Both APIs answer (native `/api`
  and OpenAI-style `/v1`), so the two clients in the design can be compared on the same model.
  The smaller ones make a good research axis: how far down does the harness carry a model?

## 2026-12-19: design review round

A Sonnet reviewer read the first design against the spec; most gaps were about time and state
across a crash.
- **Exit codes survive a dead harness.** A process started by an earlier harness can't be
  `Wait()`ed on after a resume, and its exit code would be lost. Fix: the harness starts its own
  binary as a tiny wrapper (`harness _job`) that runs the command and writes the exit code to a
  file. No shell needed, and the PID's start time guards against PID reuse.
- **"Fresh" needs a precise rule.** F1/F2 happened because an old `done` looked like a new one.
  The rule: read the job id before starting, ignore `done`/`fail` on that pre-start status
  (so `STALE` there is just the state the new run replaces), and judge only statuses with a new
  id. A job that ends while the id never changed fails as `stale_or_not_fresh`.
- **Allowlist by argv patterns, not prefixes.** A prefix like `scripts/runner` allows any
  arguments. Entries now match token by token (`re:` regexes, a final `*`), and some commands
  are always denied (`git push`, `rm`, network tools). Committing is a step kind, not a command
  the model or sheet can shape.
- **Honest limit.** An allowed script can still write anywhere; the harness's safety rules bind
  the harness and the model, not the project's own scripts.
- **Every limit has a unit.** Nudges per model call, triage per step, judge rounds per run
  chain: written as one table, because "after 2 nudges" alone was ambiguous.

## 2026-12-19: start

- **Why a harness at all.** A proof of concept ran gpt-oss:20b under opencode on a real
  multi-stage project ([requirements.md](requirements.md) §3). It executed commands and exact edits well, but failed on process:
  it trusted a stale `11/11 ok` (F1, F2), reported success over a failed check (F3), ended a
  one-shot session mid-answer on a 400-line log (F4), polled with `sleep` (F5) and searched the
  wrong folder (F6). All six are fixed by moving process control out of the model. *checked in
  those runs.*
- **Go, not Python.** The spec draft said Python + PyYAML; marco chose Go from his
  `go-template`: one static binary, no runtime to install, and good process control
  (`setsid`, PIDs, signals) in the standard library.
- **Its own repo, generic.** marco: reusable for other tasks, so project specifics are data
  (run sheet, config) and the code knows nothing about any project.
- **MCP both ways.** Client: the model can get tools from MCP servers, but only those a step
  allows. Server: Claude Code can start and steer runs and hand in verdicts.
- **Judge mode `stop` by default.** The cloud judge (GPT Sol) has usage limits, and a person
  or coordinator stays in the loop for now.
- **Tooling note.** The installed `staticcheck` can't read Go 1.27 export data, so `make check`
  runs gofumpt, vet and race tests only until it's updated.

## 2026-12-19: pathguard

- **Check the resolved path, use the resolved path.** `Resolve` returns the symlink-free
  absolute path and callers must use that, not their input. A path that does not exist yet
  (a new edit target, a run folder) is resolved through its nearest existing parent. A dangling
  symlink is refused outright: its target is unknown, so it cannot be judged. `..` is cleaned
  lexically before resolving; that is safe because the cleaned path is what is checked and
  returned.

## 2026-12-19: execx parsing and policy

- **Refuse shell syntax instead of keeping it literal.** `a | b` could be read as a pipe by the
  model and as three literal words by us; an error that names the character removes the
  mismatch. A backslash outside quotes is refused for the same reason.
- **Unknown git global options are refused.** `git --opt x push` hides the subcommand if we do
  not know that `--opt` takes an argument, so only options we know are skipped.
- **Denies match the basename of argv[0]**, so a path (`/bin/rm`, `./rm`) cannot slip past a
  name check. The deny tables are package-level data with their reasons, so the error says why.
- **Process groups, not just the child.** `make check` starts compilers, which start more
  processes; killing only the child would leave them running into the next step. `Setpgid` plus
  `kill(-pgid)` reaches all of them, and a final SIGKILL to the group after the leader ends
  catches children that outlive it. A process that escapes the group (own `setsid`) can still
  hold the output pipe, so `Wait` is bounded by `WaitDelay`.
- **A log that fails must not kill the command.** Writing to a closed log would break the pipe
  and the child would die of SIGPIPE; `Run` keeps going and reports the log error afterwards.
- **Jobs: why start time, why a test wrapper.** A PID alone says nothing after a reboot or a
  long wait; the start time in `/proc/<pid>/stat` field 22 is the cheap, standard tie-breaker. The
  tests use their own binary as the `_job` wrapper (`TestMain` switches on an env var), so no
  build step is needed. **Surprise:** a SIGTERM sent right after `StartJob` can arrive before the
  Go runtime of the wrapper has installed its handler and kills the wrapper without an exit
  file. The test waits for the job's first output; the engine treats a missing exit file after
  the job ended as "killed" (design.md §5), so this is covered there.
- **Security review of execx (two reviewers).** Findings and what we did: the deny list of names
  is always one program short (`find -exec`, `awk`, `perl`, `tee`, `dd`), so launchers,
  interpreters and file writers were added and git became an allow set of read-only subcommands
  with option denies (git accepts abbreviated long options) and a fixed environment. A command
  that exits normally can leave background processes, so the group is now killed on every end,
  with the leader kept as a zombie (`waitid` with `WNOWAIT`) so a reused group ID is never
  signalled. An exit file left from an earlier attempt could pass for a result, so `ExitPath`
  must be new; the boot ID joins the PID and start time. **Out of scope: cgroups.** They would
  also catch `setsid` escapees, but need root or a delegated cgroup, which a plain user binary
  cannot assume; the limit is documented in design.md section 7.
  *Re-review (2026-12-19, GPT Sol):* a `--` inside a git option operand hid later tokens from the
  option check (now every token is checked); a failing `waitid` was taken for "leader exited" and
  killed healthy commands (now: log, plain wait, `GroupNotCleaned`); a failed job start could
  leave the job running (now SIGTERM to the wrapper); `Incomplete` was missed on non-zero exits.

## 2026-12-19: engine without a model (task 2a)

- **Triage before or after retries?** The design flow reads "retry if left, else triage". We
  made `on_fail: retry` use its retries without a model call, and let every other step go to
  triage once. A triage `retry` for a step without retries left escalates: the sheet author
  budgets retries, the model does not widen the budget (only `fix` grants one retry).
- **`stop` still gets an incident.** `on_fail: stop` ends the run (exit 2), but a person still
  wants to know why, so the incident is written for it as well; only the `escalation` event is
  for escalations.
- **New failure types.** The design list (`expect_failed`, `timeout`, ...) had no name for a
  refused command, a capture without match, a failed edit or commit, or a job whose status said
  fail. They were added to `runsheet.FailureTypes` (`refused`, `capture_failed`, `edit_failed`,
  `commit_failed`, `job_failed`) rather than reusing `expect_failed` for things that are not an
  `expect`.
- **Journal errors are sticky.** Checking every `SaveState` and `AppendEvent` call would bury the
  logic; the engine keeps the first write error and stops at the next step boundary.
- **Paths are relative to the working directory**, not the workspace root, for `edit` and
  `commit`: the sheet's commands run there, so one relative path means one file everywhere.

## 2026-12-19: review of the step engine (task 2a, round 2)

A security and correctness review (GPT Sol) and a second one (Sonnet) found what tests written
by the author had not. The engine decides whether a step succeeded, so a false success is the
worst bug and a lost or doubled job the second worst; most findings were one of those.

- **A check on the tail is no check.** `not_contains` read the 8 MiB tail kept in memory, so a
  `FAIL` line early in a long log passed. Lesson: any check that can say "fine" must read what
  it judges in full; the in-memory tail is for display (`last_line`, incidents). The checks now
  stream the log file and fail closed when they cannot read it.
- **"Could not read" is not "empty".** A status command that timed out gave an empty baseline,
  and then an old `done` looked fresh. An unreliable reading must never be turned into a value.
- **Decide, record, then act.** The engine stopped a job and only then thought of writing why;
  a crash in between, and a job that exited 0 afterwards, turned a failure into a success on
  resume. The verdict now goes to disk before the signal. Same rule for the launch of a job:
  start the wrapper, but let it run nothing until the state knows it (go file). Four crash
  points, each with a test that injects the crash.
- **Remembering a write error is not handling it.** The sticky `journalErr` let one more
  command run after state.json could not be written. Every write now returns its error to a
  caller that stops.
- **Names are paths.** Fix ids and step ids became file names; `commit` took `*` as a glob and
  would have committed whatever was staged; `expect.files` and the run folder followed
  symlinks. All of them now go through pathguard or a strict format, and the commit step
  checks the index against the named files before it commits.
- **A resume is a new process with new inputs.** `--var` values and the config were not part
  of what a resume compared; the run now stores them and refuses a change.
- Chosen over the alternative: an unfinished launch is abandoned (new attempt) instead of
  creating the missing go file, because the wrapper may be giving up at that very moment.

## 2026-12-19: second re-review of the step engine (task 2a, round 3)

A second GPT Sol pass over round 2 found what the fixes themselves left open; almost every item
was the same lesson one level down.

- **The check has to read what it judges, again.** `last_line` still read the in-memory tail, so
  a long last line was judged by its end only. It now reads the file backwards from its end up
  to the previous newline.
- **"Durable" has an order.** The go file was created and the job recorded `started`: a crash
  after the file but before it reached the disk could lose the file while the wrapper had
  already run the command, and the resume would start a second job. The state now says
  `releasing` (fsynced) before the file exists, and a job in that phase is never abandoned; the
  cost is that a job whose go file was lost ends as `killed` instead of being re-run, which is
  the safe failure.
- **Check the identity of what you signal, then signal that thing.** `Alive` followed by
  `kill(pid)` has a gap in which the PID can be reused. A pidfd opened first and checked after
  closes it; without pidfd support we send nothing.
- **The clock of the resume is not the clock of the job.** After a late resume the timeout fired
  at once and a job that had ended in time was stopped or failed. The exit file now records the
  end time and a finished job is judged by it.
- **A path in a check is not a path in a write.** `commit` joined an absolute path to the working
  directory, and the run folder was created before the deny list was consulted; `CheckIn` looked
  at names only, not at links. All checks now run before any `mkdir`, folders are `Lstat`ed
  down from the root, and new files are opened `O_EXCL|O_NOFOLLOW`.
- **A bound on one thing needs a bound on its parts.** A status poll could run 10 minutes past
  the step's deadline; each poll is now cut at the deadline or the end of the settle window (and
  a poll cut short at the end of the window does not turn earlier good readings into
  `status_unreliable`, which our own tests showed).
- **A verdict from the clock is a guess until the exit file is read.** A timeout was final once
  saved, even when the job had really ended before the deadline and only the wrapper's exit file
  came late; the exit file is now always consulted at the end (event `timeout_overruled`).
  Likewise: `command_end` carried the tail's last line, and a tail cut exactly at a line
  boundary lost its first line to the capture (`TailStartsAtLine`).
- Chosen over the alternative: a `commit` step fails when a named file is already staged, instead
  of committing it or overwriting the index, so its cleanup can only undo what it added.

## 2026-12-19: model calls (task 3a)

The first model in the loop. The goal was a call that cannot do harm and cannot hang a run, so
most decisions are about what the model is *not* allowed to settle.

- **One conversation per call, and the call is only advice.** The agent returns the model's
  `finish_step`; the engine maps it. A triage `retry` still needs retries left, a `fix` is applied
  by the harness from the sheet's `known_fixes`, a `done` counts as `escalate`, and an
  `edit_from_words` step passes only when its `verify` does. Nothing the model writes is read
  as a result.
- **Prompt shape.** The system prompt is three sentences: who the model is, that it does not run
  commands and does not decide success, and that it answers only with `finish_step`. The user
  message carries `Step <id>: <title>`, a task text the engine writes (the failure type, what
  ran, the failed checks, the last line, the retries left, each known fix in one line), the
  result line of the last passed step and the capped output. The known fixes are described as
  what they do (`edit state.txt, replace "broken" with "ok"`), not only by id, because a 7B model
  picks a fix by reading it, not by guessing from `make-ok`.
- **`finish_step` is made per step.** `step_id` is an enum of the one step, `fix_id` an enum of
  its known fixes (with none, the description says not to use `fix`). The schema steers the
  model; `ParseFinish` still checks everything, because a local server may not enforce the
  schema. Its error text is the nudge text: "Call finish_step for step X now: fix_id must be one
  of clean, not "nope"". An invalid call is answered twice: as the tool's error result (the
  OpenAI protocol wants every call answered) and as the nudge.
- **Nudges and rounds are different limits.** Text-only answers and invalid `finish_step` calls
  are nudges (`limits.nudges`, the next miss ends the call). Asking for more tool rounds than
  `limits.tool_rounds` ends the call at once with `limit` and is not a nudge: a model that keeps
  reading files is looping, not forgetting the format.
- **`read_excerpt` cuts from the start.** `capout` keeps the end of an output because that is
  where the failure is. For a file the next part is wanted, so the excerpt keeps the beginning
  and ends with `read on with start=N`. It reserves room for that line inside the 4 KB, so the
  agent's own cap never cuts the notice off.
- **The file tools need two checks, not one.** Pathguard resolves symlinks and tells whether a
  path is inside the workspace and not denied; that is not "a file this step names". A link
  `alias.txt -> named.txt` resolves to a named file and would pass both. The tools therefore
  require the named path itself not to be a symlink.
- **Replay as a real client.** The replay is a `Client` like the others (a JSON file of
  responses, selected with `api = "replay"`), so the same code path runs in unit tests and in
  `examples/triage` through the built binary. Because it records the requests it got, tests can
  assert on what the model was told (AT 6: a 400-line output arrives as 40 lines plus the cut
  marker).
- **A model that is down is found at the first call.** Nothing connects at the start. Only a
  connection that cannot be made is retried (three tries, 1 s then 2 s): a request the server
  saw is never sent twice, and a timeout would only wait as long again. For triage the engine
  already turned any Triager error into an escalation; an `edit_from_words` step fails with
  `edit_failed` and the server's address in the incident.
- **Tests must never reach a real model.** With triage on by default, every failing step in an
  end-to-end test would have called `127.0.0.1:11434`. The e2e config now points the model at a
  closed port and turns triage off; the tests that exercise the model use the replay.
- **Record format for R22.** `model/<step>-<n>.json` has the tool definitions, the whole
  conversation, usage and timings per answer, the model's name, digest and chat template, the
  nudges and the outcome. Ollama's chat answer reports neither digest nor template, so the
  client asks `/api/tags` and `/api/show` once, after the first answer. A golden test pins the
  format because later training reads it.
- **Live smoke (qwen2.5:7b-instruct, one triage call).** A valid `finish_step` came back on the
  first answer, no nudge, 400 tokens in, 70 out, 8.7 s including the model load. It chose
  `escalate` for a "connection reset by peer" with a retry available and said that retrying had
  not helped, though this was the first attempt: the model reads the task text loosely, so the
  text should say how many attempts there were (it does: "attempt 1") and the decision must stay
  advice. Whether triage is *right* is a question for the real runs (task 7), not for this test.

## 2026-12-20: model calls, second round (what the security review found)

Two reviews of task 3a (a security review and a code review) and a live run found that the first
version trusted the model's output in too many small places. The threat model is: a small local
model whose input can be steered by whatever a failing command prints. The fixes, and why:

- **No pass without a check.** `edit_from_words` passed when "at least one edit was made" and the
  sheet had no `verify`. An edit that happened is not a result, so `verify` is now required (a
  load error with a message that says why) and `edit` refuses `old == new`.
- **Every loop needs an end, every body a size.** HTTP answers (also error answers) are read
  through a limit (8 MiB, `model.max_response_bytes`), and the text taken out of a structured
  error is cut to 2 KB. Tool calls are capped per answer (8) and per call (24), a model call has
  a deadline (5 min, or the `edit_from_words` step's `timeout`), and the context is checked
  before each tool runs: a call that timed out must not start one more edit.
- **A check followed by a use is a race.** `pathguard` resolved a path, then the tool opened it by
  name; a link swapped in between would have been followed. The file tools now open the file with
  `openat2` below a directory fd of the workspace root (`RESOLVE_BENEATH | NO_SYMLINKS |
  NO_MAGICLINKS`), write the edit to a temp file in the same directory fd and `renameat` it, and
  drop the edit if the file's device, inode, size, mtime or ctime changed since it was read.
  The simpler `O_NOFOLLOW` on the last component would not have covered a swapped directory. A
  kernel without `openat2` gets a clear refusal, not a silent fallback to the racy path.
- **A link's name must not stand for its target.** A named file `alias.txt -> named.txt` made
  `named.txt` reachable through a name the sheet had listed. The allowed set is now built once
  and leaves out every named file that is a link or behind one, so the real file is not
  reachable through the link's name either (the check on the final component only was not
  enough: a link in a folder on the way counts too).
- **Be strict about what is required, relaxed about what is extra.** `edit` with a missing or
  `null` field used to run with an empty string; now it is an invalid call. Unknown extra
  fields used to make a `finish_step` a nudge, but a 7B model adds fields all the time and none
  matters, so they are ignored everywhere. `result_line` is one line of at most 200 characters,
  `notes` at most 300, and no control characters (a model's note ends up in a terminal).
- **Untrusted text is escaped where people read it.** Command output and model text go through
  `capout.Escape` in the CLI's event lines, `status` and incident files; control, format
  (bidi override) and line-separator characters become `\uXXXX`.
- **The run folder is private.** 0700 and 0600: it holds what commands printed. Credentials in an
  endpoint URL are sent as basic auth and kept out of the URL, so no error message can show them.
- **Round three, what was only partly fixed.** The workspace root was still reopened by path on
  every file access, so a swapped root or ancestor link was followed: it is now opened once
  (`O_NOFOLLOW`) and the fd is kept until the run ends. `edit` checks the context right before
  the rename, so a timed out step does not change a file. Opening an old run tightens its
  folders and files to 0700/0600 (by fd, no links followed). A replay file that is a FIFO blocked
  the open; it is opened `O_NONBLOCK` and refused as not a regular file.
- **The prompt has a budget too.** Everything derived from a command (what ran, each failed
  check, the last line, the previous result line) is single-lined and cut to 300 characters, at
  most five failed checks are listed, and the whole first message is at most 8 KB: the output
  gives way first, the task text last. A test feeds 1 MB into every part.
- **Smaller config values that could not work are refused:** `output_lines` below 5 and
  `output_bytes` below 512 leave `read_excerpt` no room for its closing line.

The prompt was also rewritten after the live run of round one, in which the model said "a retry
did not help" on a first failure. The triage text now says which attempt it is ("This is the
first failure; no retry has run yet."), the retries used and left, the step's `on_fail`, what the
failure type means in a line, each known fix by id and what it does, and three decision rules.
Triage is offered `retry`, `fix` (only with known fixes) and `escalate`; `edit_from_words` is
offered `done` and `escalate`: a role that is not asked "is it done?" gets no `done`.

- **Live check after the rewrite (qwen2.5:7b-instruct, one triage call, same scenario).** A valid
  `finish_step` on the first answer, no nudge, 418 tokens in, 58 out, 5.8 s. It again chose
  `escalate` for a connection reset on a first failure with a retry left, with the note "Failed
  to fetch data, possibly due to network issues." This time it did not claim that a retry had
  failed, so the facts in the text are read; but it does not follow "retry when the failure looks
  temporary" for a network error. One call proves little; if real runs show the same, the next
  thing to try is a worked example in the prompt, not more rules. The decision is advice either
  way: escalating is the safe answer.

## Task 4: the judge and fix lists

- **The fix list is not a run sheet.** (Superseded in round 2 below: it became a list of run-sheet
  steps after all, with the sheet's rules and a few extra ones.) The first design reused `edit` steps for `fixes.json` and
  rejected unknown fields. But the file comes from a judge, a person or a tool, so strict
  parsing is the wrong kind of strict: a field a newer judge adds (`reason`, `confidence`) should
  not make the whole list useless, while a missing `old` or a wrong type must reject all of it.
  So the fix list got its own tiny format (`edits` with `file`, `old`, `new`, `reason`) and only
  exact edits: an `edit_from_words` entry would let an untrusted file steer a model, and the
  commit message belongs to the sheet, not to the file.
- **All or nothing needed a check phase.** Applying edit by edit and undoing on failure leaves a
  window where the tree is half fixed, and an undo can fail too. `ApplyEdits` reads every file
  once, applies its edits in memory (so two edits of one file compose, the second sees the
  first) and only then writes; the undo exists for the later failures (verify, commit), and
  refuses to overwrite a file somebody changed since.
- **A failed verify must undo the edits.** Otherwise a retry fails on "old text not found",
  which hides the real failure. The same goes for a failed commit.
- **`fixes` of `apply_fixes` became optional.** The sheet cannot name a file in a round folder
  that does not exist yet, and a variable would need a capture that the judge step does not
  produce. "The last verdict's fix list" as the default, kept in `state.json`, needs nothing from
  the sheet. The price: the step after an approval does nothing, and says so in its result.
- **A judge step has no `on_fail`.** Retrying a packet whose summary says FAIL until it says
  PASS is exactly what AT 3 forbids, and a model has nothing to advise on a verdict. All its
  failures escalate (exit 3), `on_fail` is ignored for it.
- **`stop` keeps waiting on a bad verdict.** A typo in `verdict.md` should not cost a round (and
  one of only three): the run escalates with `judge_failed` and keeps `judge_wait`, so the file
  is corrected and the run resumed. A verdict that was read ends the wait, also a rejection: the
  next resume then starts a fresh round, which the limit counts.
- **Placeholders fill arguments, not command lines.** `judge.command` is split first and
  `{packet}`/`{round}` replaced inside the arguments, so a packet path with a space is still
  one argument and nothing in a path can add one. The command also has to pass the allowlist.
- **Open:** a judge, its `apply_fixes` and the next judge are three steps of the sheet. A loop
  ("until approved, at most N rounds") would need `then` (the follow-up run) or a jump back;
  deferred until a project needs it.

## Task 4, round 2: what the reviews found

The first version of the judge and `apply_fixes` passed its own tests and two reviews found it
wrong in ways the tests could not show, because the tests only did what the author thought of.
What was found, and what it taught:

- **I built a different R9 than the one written.** The requirement says a fix list holds R1
  steps (`edit` and `edit_from_words`) and a commit message; I had decided that taking a
  model-made edit from an untrusted file was unsafe and invented `{"edits": [...]}`. The
  decision was not mine to make. The safety concern is real, so it moved to where it can be
  solved: the model's `edit` tool and the fix list's paths go through the same refusals
  (`.git`, the protected files), the `verify` of every step is a command the allowlist must
  permit, and the whole thing runs in a transaction. Lesson: when a requirement and my taste
  differ, say so and ask; do not build my taste and document it as a "decision".
- **"Verdict from the packet" was not read.** R8 reads `verdict.md` and `fixes.json` back from
  the packet, and I hard-wired the round folder. `judge.verdict_dir` with placeholders fixes it,
  and made `{round}` ambiguous (a folder in `judge.command`, a number everywhere else), so
  `{round}` is the number now and `{verdict_dir}` the folder.
- **A fix list could rewrite the harness.** Anything the guard allowed was editable: the config,
  the run sheet, the run's own state, `.git/hooks`. The guard's question (inside the workspace?
  denied?) is the wrong question for untrusted edits; the right one adds "does this file decide
  what the harness does next?". The list lives in one place so it cannot drift between the two
  callers (fix list, model tool).
- **A verdict could be a link, and a limit could be raced.** `Rel` resolves the last component,
  so a `verdict.md` symlinked to another workspace file was read; hard links were not looked
  at; "stat, then ReadAll" lets a file grow past its limit. All three are the same mistake:
  checking a path or a size in one step and using it in another. The fixes are in the read
  itself (openat2 with no symlinks, `fstat` of the open file, a limit-plus-one read).
- **"Done" is a claim, so it needs a check too.** `CHANGES REQUIRED` with a fix list set a
  pending state that nothing forced anyone to consume: a sheet with a judge and no
  `apply_fixes` ended `done`, a second judge step judged the unfixed tree. A false pass is the
  worst bug this tool can have, so the end of the run now looks at the debt.
- **Undo closures are not crash safety.** The in-memory `undo` of the first version did nothing
  after a crash between "files written" and "commit made"; a resume then applied the edit a
  second time (`foo` -> `foo bar` becomes `foo bar bar`: the new text contains the old one, so
  the edit still "fits"). A transaction on disk (backups first, a phase after each stage,
  restore everything and start over) is the only thing that is right at every crash point, and
  "restore all, redo from scratch" is simpler than trying to continue from the middle. The
  tests crash the engine after every stage; the case that needs the trailer in the commit
  message (HEAD moved, did we do it?) only exists because that test was written.
- **A rename that worked is a write.** Counting a file as "written" only after the directory
  fsync succeeded left a replaced file out of the rollback. With restore-everything the
  question disappears; with a per-file list it had to be answered correctly once.
- **Rollback can fail, and then nobody may try again.** A second attempt on files that could
  not be restored would edit unknown content. The step fails as `recovery_required` and skips
  retry, triage and `on_fail: stop`, and names the backup folder.
- **Cost of the rework:** the second pass is bigger than the first. The cheap parts were the
  checks (placeholders, limits, links); the expensive one was the transaction. The first version
  was about 70 lines for `apply_fixes`; the transaction is about 250 and its tests are twice
  that. Worth it: the failure it prevents is silent corruption of a project's files.

## Task 4, round 3: the gaps between the steps

Round 3 is about the seams: what is protected only because the name was known early, what is
cleared before the thing it protects is safe, what is decided from HEAD alone. A follow-up sheet
whose name came from a capture was not on the protected list, so a fix list could rewrite the
sheet that runs next; it is protected when the step runs, before any fix is planned. The backup folder was created and its files fsynced, but not the names of the
folders around it, so after a crash the files could be written while their backups were not
found; the folders are fsynced before the first target is written. The recovery unstaged every file of the transaction, including staged work of the
person's own; targets with staged changes are refused up front now, and only the files the commit
staged (recorded before it starts) are unstaged. Recovery asked "is HEAD our commit?", which is wrong as soon as anybody commits on
top; it now looks for the trailer in the history since the recorded HEAD, and a moved HEAD
without our commit is `recovery_required` instead of a guess, because the wrong guess (restore
files under a commit that holds the fix) loses committed work. A `git commit` that fails after
it updated HEAD (a slow hook) gets the same check before any file is put back. The step cleared `pending_fixes` in memory before the follow-up was started, and the
save that recorded the follow-up's id carried the cleared value; a crash right after it made the
resume see "nothing pending", pass the step and never start the follow-up, which is a skipped
step, the worst kind of bug. The step now finishes a recorded transaction before it looks at
pending fixes, and clears them last. A follow-up that died before it wrote its state is relaunched on resume, but its log was
`harness.log`, created exclusively, so the second launch failed on the first one's file for good;
every launch has its own `harness-<n>.log` now. A `verdict.md` left in a shared verdict folder by an earlier round was read as the answer
to the next one (an `APPROVED` nobody gave this time), so old answers are moved aside before the
request is published and a verdict has to be at least as new as its request. The check is on
the modification time of the file that is read, because a check on a path and a read of another
file is the mistake of round 2 again.

## Task 5: MCP in both directions (client)

- **Official SDK, not a hand-rolled protocol.** The Go SDK of the protocol (v1.9.1, the newest
  stable tag when this was built) gives the client, the server, the in-memory transport the
  tests use and the JSON Schema validation (`jsonschema-go`). Adding it also raised
  `golang.org/x/sys` to the version the SDK needs.
- **The SDK starts child processes, but not the way `execx` does.** Its `CommandTransport` kills
  only the leader, and a server that starts helpers would leave them behind. `execx.StartService`
  starts the server in its own process group with the leader-not-reaped rule of `execx.Run`, and
  the SDK's `IOTransport` talks over its pipes. The test has the server start a `sleep` and
  checks that it is dead after `Close`.
- **A failing server must not fail a run.** The model's call is the unit that degrades: a server
  that does not start leaves its tools out of that call (with a warning), and every failure of
  a call (schema mismatch, timeout, `isError`, a server that exits) is an "error: ..." answer
  the model can react to. The test server's `die` tool calls `os.Exit` in the middle of a call.
- **The model sees the tool names with `__`, the sheet with a dot.** The first version offered
  `<server>.<tool>`, which the replay test passed through, and noted that OpenAI-compatible
  servers restrict function names to `[A-Za-z0-9_-]{1,64}`. A real model API would have
  refused every request with an MCP tool in it, so the name is now made for the model
  (`<server>__<tool>`, other characters `_`) while sheets keep the dotted form that names a
  server unambiguously. Sanitising can make two names equal, which is refused when the engine is
  made, not discovered by the model API in the middle of a run.
- **The server starts runs the way the CLI does, not a second way.** `run` and `resume` call
  `cli.Env.Launch`/`LaunchResume`, which `run --detach` and `resume --detach` use too, so a run
  started by a coordinator has the same log, session and lock behaviour as one started by a
  person. Getting there meant splitting `Env.Run` (options, engine, detach) and giving
  `resume` a `--detach`. The server's own tests start the real binary: a mocked launcher would
  not have caught that a detached child needs the config next to the sheet.
- **One code path for verdicts.** `submit_verdict` does not write files itself: it calls
  `engine.SubmitVerdict`, so the MCP route has exactly the checks of `harness verdict` (fix list
  parsed, round folder from `state.json` and inside the workspace, run lock). The only things it
  adds are the ones a remote, untrusted caller needs: the exact verdict words, size caps and
  escaped reasons. The verdict is written *before* the resume starts, so a failing resume leaves
  a valid verdict and an error that names the `resume` tool; the opposite order would resume a
  run that finds no verdict.
- **Standard output is the protocol.** `harness mcp` shares the code of the other commands,
  which print their result lines to `cli.Env.Stdout`; one stray line there would corrupt the
  stream. `Serve` points that writer at standard error, and the stdio test (the built binary,
  driven by the SDK's own client) is what would show a regression.
- **Stdio servers are not under `commands.allow`.** The allowlist binds what a sheet or a model
  makes the harness start; an MCP server is started from the owner's config. Said in the docs so
  nobody reads the allowlist as a guarantee about MCP servers.

## Task 5 fix round: who is trusted over MCP

- **Threat model.** The people and programs that call `harness mcp`, and the answers of the MCP
  servers a model uses, are untrusted. `harness.toml` and the sheets its owner wrote are trusted.
  Everything below follows from that line, not from a list of attacks.
- **A workspace is full of files the owner did not write.** The first version of `run` took any
  workspace file as a sheet. A sheet is code (it names commands and edits), and the workspace
  also holds what a coordinator wrote, what a fix list created and what a model edited. So the
  owner names the sheets (`[mcp] sheets`, globs relative to the workspace); an empty list means
  `run` is off, which is the safe default for a config written before MCP existed. The harness
  folder and the verdict folder stay refused whatever the globs say, so a too wide glob such as
  `**` cannot reach what the harness itself writes.
- **Variables are code too.** `--var` values are substituted before a command is split and
  go unescaped into regexes, which is right for the owner and wrong for a caller of `run`. The
  MCP route has its own flag (`--caller-var`) with three limits: only names the sheet declares,
  a plain character set with no leading `-`, and `regexp.QuoteMeta` in regex fields. The
  character set already keeps shell and option syntax out; the quoting covers what it leaves
  (`.` and `+` are legal in a value and special in a regex). The difference is stored in
  `state.json`, because a resume is a new process that would otherwise forget it.
- **The transport's errors carry the URL.** Go's `url.Error` and the SDK's wrapping print the
  request URL, and a URL in a config often has a token in its query. Redacting only the
  `user:password@` part (as the model clients do) was not enough; the MCP client now replaces the
  whole URL and its query by the server's name in every error text, and the test dials a closed
  port with a secret in the query to see that none of it comes out.
- **A verdict needs to say which question it answers.** A run that goes through several judge
  rounds waits for a verdict again after each `CHANGES REQUIRED`. A coordinator that repeated a
  call, or answered an older `request.md`, would have approved a round it never read. The round
  number is now part of the call (required over MCP, optional with `harness verdict --round`)
  and is compared with the waiting round under the same lock that writes the verdict.
- **The allowlist is only as good as the files it names.** `[mcp] sheets` makes a sheet
  trusted for callers, but a run (its fix list or the model) could still rewrite that sheet,
  and the next `run` call would start the edited text with the owner's authority. Protection
  is now by glob, checked at edit time in every run, because the list names files that may not
  exist yet and the run that edits is not the run that starts them.
- **A schema is code for the validator.** The tool's input schema comes from the server, and
  the JSON Schema library follows `$ref` with no depth limit, so `{"$ref":"#"}` exhausts the
  stack, which is a crash, not an error, and happens before any timeout can apply. Catching it
  needs a static check; refusing what cannot be checked (`$id`, dynamic references) is cheaper
  than modelling it. Cost: a tool with such a schema is left out, with a warning.
  (Superseded, see the next entry.)
- **Redacting a URL is matching every spelling of it.** `net/url` masks a password as `xxxxx`
  and `url.Error` prints the URL it was given, so replacing the configured string found only
  one of several forms (found by a reviewer reading the Go source, not by our test, which used
  a query only). The replacer now carries all forms, longest first, and a `*url.Error` is
  unwrapped to its operation and cause so the URL need not be matched at all.
- **Do not mirror an untrusted-input interpreter with a second static analyser.** The cycle
  checker for tool schemas tried to predict what the JSON Schema library would do, and three
  review rounds kept finding inputs it judged differently: keyword spellings the Go decoder
  accepts in any case (`$REF`), a `%2F` in a reference decoded after the pointer was split, and
  fan-out below `properties` that the count missed. Each fix was another piece of the library's
  semantics copied by hand. The way out was to stop running the interpreter: the harness now
  checks arguments with a validator of its own for six keywords, on plain maps, with exact keys,
  a depth of 32 and 10 000 visits, and leaves everything else (including `$ref`) to the MCP
  server, which has to validate its own input anyway. A bound on something we own is simple to
  state and to test; a prediction about something we do not own never is. At the bound it fails
  open, because the check is only a courtesy to the model and refusing large but valid calls
  would cost more than passing a doubtful one on. Side effect: `jsonschema-go` is no direct
  dependency any more.
- **The report counts from the journal, one pass, no records.** `model/*.json` holds the same
  token counts as the `model_result` events but is a file per call, some of them large; the
  journal is one stream with a line cap, so the report reads only that. "Unattended" had to be
  defined by what the journal can show: no `resume` event. It also marks a resume after a
  plain crash as attended, which is the honest reading (a person or script had to step in), at
  the price of calling a run that merely survived a power cut not unattended.
- **A replay is a sequence, and triage asks after every failure.** The first draft of the
  fake project ran its one-failure sheets with the project's replay model and they consumed
  the answers meant for the sheet that triages: the model's "fix check" came in for a failed
  `build` step and was nudged and refused. Scenario sheets that are not about the model now run
  with `limits.triage = 0`; only `sheet.yaml` and `early-stop.yaml` use a replay. Also: a
  model that answers "(Continue output in the next reply.)" three times does not end the run
  with `no_finish_step`; triage turns it into "escalate" and the step's own `expect_failed`
  stays the reason, which is the better record (the check failed, whatever the model said).
- **First live smoke run (2026-12-20, `make smoke`, gpt-oss:20b on Ollama).** One triage call
  for the fake project's failed check: 761 tokens in, 230 out, 2.7 s of the 3.0 s run, a valid
  `finish_step` on the first try (decision `fix`, fix id `repair`), no nudge; the retry then
  passed, so the run ended done. The tool call itself is
  short (an estimate of about 50 of the 230 output tokens); the rest is reasoning that the
  server counted and the record does not keep, so output tokens overstate the answer and a profile
  that caps them could cut the time. The model's `notes` say "Replaced FAIL with PASS", in the
  past tense, before the fix was applied: it describes what it expects the fix to do. The same run showed a bug in
  the report that no replay test had: a known fix's edit is a step of its own in the journal, so
  the first report said "2 of 1 steps reached". Live runs find what fixtures that were written
  from the same mental model cannot.
- **Untrusted text in a report is a rendering attack, not only a terminal one (2026-12-20,
  review of the report).** `capout.OneLine` made journal text safe for a terminal, but report.md
  is read by Markdown renderers and returned by an MCP tool to another model: a step id such as
  `# Done` or `[x](http://e)`, or a verdict with HTML, could make a heading, a link or a fake
  row. We chose code spans over backslash-escaping every Markdown character: the raw file stays
  readable, inside a span nothing is interpreted, and the only characters to neutralise are the
  backtick (cannot be in a span), `|` and a backslash (cell and span ends), which become
  look-alikes. The cost is that those three characters are not shown exactly. The same review
  found that a report must say when it is built from damage: a torn or over-long line or a
  missing `run_end` now turns "unattended" into `unknown` and every count into a lower bound,
  because a quiet wrong number is worse than a flagged partial one.
- **Two writers of report.md (2026-12-20, review of the report).** `harness report` used to
  rewrite `report.md` on every call, also while the run was live and about to write its own
  final one at the end; an older report could replace the newer. Rather than make the engine
  wait for a reader, the command now writes only if it gets the run's lock without waiting, and
  otherwise prints "live, not saved": a live report is a view, the file is the run's own record.
  The same pass made `--json` escape Unicode bidi and format characters, because Go's encoder
  leaves them raw, and a terminal shows them as something else.
- **Read less, say what was not read (2026-12-20, second review of the report).** A per-line
  cap did not bound the journal, so the report now stops after 64 MiB of it and says so; a
  missing or empty journal is incomplete evidence, not an unattended run. Failure names used
  to come from `runsheet.Parse`, which validates and expands variables: for a label that is
  more work, and more allocation, than the sheet's size justifies, so only that one YAML field
  is decoded. The lesson of the round is that every limit needs a visible trace: what the caps
  cut is counted, and the summary block, the one thing an MCP client sees of a long report,
  carries the count. The report also keeps the latest verdict past its cap, since the last
  word of a judge loop is the one a reader needs most.
- **Tests silently used the real model (2026-12-20).** Two resume tests ran a sheet whose step
  fails, with a config that had no `[model]` and the default `limits.triage = 1`, so the
  harness made a real triage call to the local Ollama on every run of the suite. It passed
  when the GPU was idle and failed once the machine was loaded, and nothing in the test said a
  model was involved. A rule in the docs ("tests never use the real model") had not stopped it,
  since a triage call that fails is handled as an escalation and the tests still passed. So the
  rule became a guard: `HARNESS_OFFLINE=1`, set by `make check`, makes the real clients refuse
  every request before any I/O. An environment variable rather than per-test discipline, because
  the next config someone writes will forget `triage = 0` again; the guard also made the one
  test that wants the real client (an unreachable port) say so explicitly.

## Task 4b, part 1: the sandbox in containers

What the first probes and tests of the podman backend showed (podman 6.1.4, rootless, this
machine, 2026-12-20):

- **A container costs about 0.7 s end to end** (create, init, cgroup check, start, run a
  one-line command, inspect, remove), of which `create` is the bulk (1.1 s the first time,
  then less); `init` is 0.18 s and `start` 0.08 s. A step that runs a build for minutes does
  not notice; a sheet of many tiny steps does. A timeout stop with `--time 10` of a container
  whose process ignores nothing took 1.7 s in total with a one second timeout.
- **`podman inspect` has no cgroup path in 6.1.4.** The `State` has `Pid` after `podman init`,
  so the cgroup comes from `/proc/<pid>/cgroup`; the container's own limits are in the
  `.../libpod-<id>.scope/container/` folder (`memory.max` 67108864 for `--memory 64m`, `pids.max`
  50, `cpu.max` `100000 100000` for `--cpus 1`). All three held, with `cpu memory pids`
  delegated to the user, so the "verify before start" rule of §14 is cheap and testable.
- **OOM is reported.** Writing 200 MB into a 512 MB `--tmpfs /tmp` of a 64 MB container ends
  with `OOMKilled: true` in the inspect after about 2 s: the tmpfs pages count against the
  container's memory, as the design said.
- **A `setsid` background process dies with its container** (`podman stop` reaches it through
  the container's cgroup; checked with `pgrep` on the host afterwards), which the host-side
  process group could not do.
- **`podman rm --force` of a missing container exits 0, `podman container inspect` of one
  exits 125** with "no such container", and `podman image inspect` says "image not known":
  the client maps both to `ErrNotFound` by message, since the exit code is the same as for any
  other error.
- **`podman inspect <name>` also finds images;** the client always says `container inspect`.
- **Why the id check lives in the client.** `Stop`, `Remove` and `Wait` refuse anything that is
  not 64 hex digits. A name or an id prefix could match a container that is not ours, and the
  rule of the design is that only a recorded id is ever acted on; putting the check where the
  podman argv is built means no caller can forget it.
- **Cleaning up a crashed attempt never continues it.** The long-job handshake re-attaches to
  a job because a job is worth keeping; a plain step is cheap to run again, and a half-run
  command can have changed the workspace in ways the log does not show. So `Abandon` removes
  the container (stopping it first when it still runs) and the step makes a new attempt.
- **A tmpfs over a folder copies the folder into itself (found 2026-12-20).** The first engine
  test failed with `crun: write: No space left on device`, and only for the `harness/` folder
  that was meant to be hidden under a 4 KiB tmpfs. Bisecting the `podman create` flags showed why:
  podman copies the existing content of a mount's destination into a new tmpfs (`tmpcopyup`,
  the default), so the tmpfs was not empty, and the 4 KiB filled up. With a larger size it would
  have worked and shown `harness/runs/...`, the run's `state.json` included. The hidden-folder
  mount now says `notmpcopyup`, and the boundary test reads `harness/runs/*/state.json` from
  inside the container. The lesson: the failing size was the only symptom of a leak that a
  green test with a generous size would have hidden. Test the boundary (can the command read
  it?), not only the mount.
- **An OOM kill takes one process, not the container.** A first memory test used
  `head ... > /tmp/big; echo survived` and printed `survived`: the kernel killed `head`, the shell
  went on. The container's `OOMKilled` flag was set, which is what `resource_limit` reads,
  so the step failed correctly; the test now `exec`s the writer so the exit code too is 137.
- **The log format is simple, and silence is the risk.** conmon's k8s-file records are
  `<time> <stream> <F|P> <text>`, one per write of the process, `P` for a piece of a line. A
  decoder that lets a line grow without bound, or quietly drops a record it cannot read, would
  turn a hostile or merely chatty process into a memory problem or a passing check. So the
  decoder holds one line (64 KiB), counts everything it drops and reports `Incomplete` with
  the reason; `expect` then fails instead of passing on part of the output.
- **Never let the empty field be the last (`podman info`).** `harness sandbox check` read five
  tab-separated fields from `podman info --format`; the client trims trailing whitespace, so a
  machine without `pasta` (an empty last field) lost the tab and the whole line looked broken,
  reported as "podman is not installed". The fake-runner test with an empty field found it; the
  empty-able field now sits in the middle.
- **Timings of a one-step run on this machine** (alpine-based test image, `network none`,
  64 MiB `/tmp`): a boxed `command` step from `harness run` to `done` took 0.9 s in all, a
  resource-limit stop by the log budget 0.7 s, a timeout stop with `--time 10` 1.5 s, a crash
  resume that has to stop and remove a running container about 2 s. `harness sandbox clean`
  of a workspace with no leftovers is instant.

## Task 4b, part 1, fix round: what the reviews found

- **A symlink is a mount source of its target.** `--mount type=bind,source=<link>` follows the
  link, so a protected path that was a symlink to a file of the user's `~/.ssh` was mounted and
  readable in the container (probed). The same holds for a deny entry, and for a folder on the
  way. Every path now goes through `EvalSymlinks` against the workspace's real root and must come
  back unchanged; the resolved path is source and destination. A deny entry that is a link, or
  that names the workspace through a link from outside, is refused instead of skipped, because
  skipping it is exactly how the secret stayed visible.
- **Git finds a repository by walking up, and a command can plant one.** The harness's `git
  commit` runs on the host, and git reads the repository's config: `commit.gpgsign` with
  `gpg.program` names a program, and with the sandbox on a `.git` that did not exist at the start
  is not mounted read-only, so a command can write it (probed: the program ran as the user). The
  read-only mount protects the repository the run started with; the fix for the other case is
  not to look: the engine finds the repository once at the start, pins `GIT_DIR` and
  `GIT_WORK_TREE` to it for every host process it starts, and `commit` refuses when a repository
  appears that the run did not have.
- **The Containerfile was documented as protected and was not on the list.** The container
  mounts it read-only, but a fix list or the model's `edit` runs on the host, where the next
  `harness sandbox build` would build what they wrote. `protectOwnFiles` now names it; a test
  edits it through a fix list.
- **Two defaults of `podman create` that undo the plan.** The image's ENTRYPOINT is kept, so
  an image that declares one gets the checked argv as arguments and runs something else (a test
  with `ENTRYPOINT ["/bin/false"]` failed the step until `--entrypoint ''`). And podman copies
  the host's `http_proxy`, `https_proxy` and `no_proxy` into the container; a proxy URL may carry
  a password, and a `network: none` container has no use for it. `--http-proxy=false` always.
- **The hard-link check looked at the listed files, not at what is below a folder.** A link
  to `.git/config` or to a file of a hidden folder, made before the run anywhere in the
  writable workspace, is a writable alias that no mount covers (a mount protects a name, not an
  inode). The check now walks the protected and hidden folders. It cannot tell a link inside the
  workspace from one outside it, so a repository cloned from a local path (git hard-links the
  objects) is refused too; `git repack -a -d`, or a fresh `cp -r`, makes it single-linked. The
  walk is capped, because a refused run is better than an unchecked one.
- **Evidence, deadlines and sizes need the runtime's word, not our timing.** Four races of
  the first attempt code. A failed `create` was taken for "no container" although a cancelled
  call can come after the container exists; the record is now kept until the exact name is
  looked up. A failed inspect after the end still checkpointed `ended` and removed the
  container, which destroyed the only record of the exit code; now the container stays. The
  timeout was a timer started after the saves and calls that follow `podman start`, and its
  verdict depended on whether the timer or `podman wait` won a `select`; now the deadline is
  `StartedAt` plus the timeout and the verdict compares `FinishedAt` (a test fake that
  hard-coded a start time in UTC showed it: the "now" of the machine was before it). And a log
  checked only by a 250 ms poll can be far over `log_max` when the command ends in between,
  and a decoder that budgets the plain text still scans an endless partial record: the budget
  is raw bytes now.
- **Values that end up in podman's argv were validated too loosely.** An image reference of
  `--privileged` in a sheet would have been an option to `podman create`; a device of
  `/dev/../etc` or `/dev/x:/etc/y` passed the `/dev/` prefix check; a mount that contains the
  workspace would carry the folders around it into the container. All are checked at load now,
  and an image id read from podman must be 64 hex digits. The `[sandbox]` section is in the
  config hash (the config is hashed whole), so changing it makes a started run unresumable:
  that is intended, a resume must not mix two sandbox configurations.
- **A per-run lock does not keep two runs apart, and cleanup that waits for the next boxed
  command is too late.** The run lock only stops two processes from driving one run; a second
  run in the same workspace, or a new run after a crash that left a container running, would
  write beside a container of the first. Admission is now a workspace lock plus a durable list
  of container ids that is checked against podman (an unanswered question is a refusal). The
  follow-up run of `apply_fixes` found a deadlock in the design on paper: the starter waits
  for the child's first state, the child waits for the lock the parent holds; the parent
  releases it for the start. And `Resume` used to clean a leftover container only inside the
  next boxed command, so a resume refused for a changed sheet, or one that escalated on a
  triage, left it running; cleaning now comes first.
- **"No answer" is not "ended".** The second review found three places where a failed call
  was read as a finished container: a failed `stop` or `wait` still led to the record being
  marked ended and dropped from the admission list while the container ran (a failed removal
  afterwards would then have let a second run into the workspace); a failed `start` was
  discarded without evidence although the process may have been made; and an inspect that
  failed for the start time gave the command a full new timeout. Each now needs the
  runtime's confirmed state, and the fallbacks lean towards the earlier time and the kept record.
- **Protect every repository of the workspace, not the one at the root.** Pinning the harness's
  git to the repository found at the start does not help when that repository, or any other,
  lies below the root and stays writable in the container: its `.git/config` can name a program
  that host git runs. The mounts now cover every `.git` found by a bounded walk of the workspace
  plus the pinned repository's dirs.
- **Git objects are hard links on purpose.** The hard-link refusal below protected folders
  broke a repository that had been cloned from a local path: git hard-links the read-only object
  files between the two. Only regular files without write bits below the pinned repository's
  `objects/` (and its common dir's) are exempt now. Round 3 closed the hole this left: the
  container's user owns such a file, so a second name in the workspace (or any name it can
  reach) could be `chmod`-ed and the shared inode overwritten. The check compares each exempt
  object's link count with the names found below the `objects/` folders; any other name is
  refused, which includes the original of a local clone (its objects are linked from outside the
  workspace). Simple over clever: such a clone needs `git clone --no-hardlinks` with the
  sandbox on.
- **A lexical overlap check is not one.** The `[sandbox] mounts` entries were compared with the
  workspace root as strings, so a symlink outside the workspace that points into a hidden
  folder passed, and podman follows a symlink used as a bind source. Mounts take the same
  treatment as the workspace's own paths now: no symlinks, and the overlap is judged on the
  resolved paths at every attempt, since a link can be made after the config was loaded.
- **A flaky resume test was a real race.** `TestResumeContinuesAStoppedRun` failed once in a
  full `make check` with "make run ... private: no such file or directory". Run ids were not the
  cause (`CreateAt` already adds a suffix for a taken id): `Open` tightens the permissions of a
  run folder that the run's own process may still be writing in, and a temporary file listed
  there (state.json is written through one) was renamed before `Open` reached it. A name that
  vanishes is skipped now; a test with a thread that makes and removes a file reproduces it.
- **A podman call can hang, and then nothing enforces anything.** The lifecycle called podman
  with the run's context only, so a `start`, `inspect` or `stop` that never returned held off
  the step's timer (armed after them) and the cleanup. Every call but `wait` has a deadline
  now, and the step deadline counts from before `start`: a start that hangs after the process
  was made still ends in a stop at the deadline.
- **A container that may still run is not an ordinary step failure.** It stayed recorded, but
  the step failed like any other, so `on_fail: retry`, triage or a known fix could start the
  next command beside a container that might still be writing. It is its own reason
  (`sandbox_unconfirmed`) now and ends the run at once; the resume reconciles it before anything
  else. A fix step that hits it only fails the fix, and the run then ends for the original
  failure: the container stays recorded either way.
- **The command line refused before the engine reconciled.** `Resume` removes a run's leftover
  container before any refusal, but `harness resume` read the sheet, checked the run's status
  and ran `CheckResume` first, so a refused resume (or a refused detached one) left the
  container running. The reconcile is its own engine call now (`ReconcileContainers`, under the
  run and workspace locks) that the command line makes before it reads anything else.

- **A container nobody can look at was left running.** When `podman start` timed out and both
  inspects after it failed, the harness kept the container's record but never asked it to stop,
  so a hung runtime could leave the command running until a resume. Not knowing the status is
  now a reason to stop, not to wait: the container is stopped by its recorded id before the
  outcome is given up (GPT Sol, third check).

- **Turning the sandbox off hid a run's containers.** The reconcile on resume was gated on the
  current `[sandbox] mode`, so a run that used containers and was resumed with the sandbox off
  (refused for the changed config) left its container running. The gate is what the run's
  state records now (GPT Sol, third check).
