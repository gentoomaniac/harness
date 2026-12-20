# Using the harness

The harness runs a **run sheet** (a list of steps, in YAML) in a **workspace** (a folder it
may write to), under the rules of a **config** (`harness.toml`). It runs the commands, waits for
long jobs, checks every result against the real output and stops or escalates when a step
fails. This page is the quickstart and the reference of the commands. The formats are in
[runsheet.md](runsheet.md) and [config.md](config.md).

Sheets with `command`, `long_command`, `edit`, `edit_from_words`, `commit`, `judge` and `apply_fixes` steps run today.
The model (a local one, by default Ollama) is asked in two places: what to do after a step
failed (retry, apply a known fix, or escalate), and for `edit_from_words` steps. It never decides
that a step passed. A step's `model_tools` let those calls use MCP tools (`[[mcp.servers]]` in `docs/config.md`), and `harness mcp` lets a coordinator drive the harness. `harness report` writes the run report.

The harness does not connect to the model when a run starts. A run whose model is down fails at
the first model call, with the server's address in the message: the step escalates (or, for
`edit_from_words`, fails with `edit_failed`), and `harness resume` continues after you fixed the
server. `--dry-run` shows which model a run would use and which steps need it.
`examples/triage` is a runnable sheet that uses a replay model (recorded answers), so it needs no
server; `examples/flaky-project` is a fake project with one sheet per failure of the requirements.

## Quickstart

Install (needs Go and `gofumpt`, see the README):

```bash
make install            # puts the binary in ~/bin/harness
harness -V
```

[`examples/hello/`](../examples/hello) has everything below (copy it and run it there). A project
needs a config, the scripts its sheet runs (the example has a fake long job, `job.sh`), and a run
sheet:

`harness.toml`

```toml
[workspace]
root = "."                       # the folder the harness may write to (relative to where you run it)

[commands]
allow = [["echo", "*"], ["./job.sh", "*"]]   # only commands that match may run
```

`sheet.yaml` (three steps: a command, a long job and an exact edit; the example has comments)

```yaml
name: hello
vars:
  seconds: "2"
steps:
  - id: greet
    kind: command
    command: echo hello
    expect: {last_line: '^hello$'}
  - id: build
    kind: long_command
    command: ./job.sh run ${seconds}
    status: ./job.sh status
    status_id: '^STATUS \w+ (\S+)$'
    fresh: true
    done: '^STATUS done '
    poll: 1s
    settle: 1s
  - id: edit-notes
    kind: edit
    file: notes.txt
    old: draft
    new: final
```

Run it:

```console
$ harness run sheet.yaml --dry-run      # what would happen; changes nothing
$ harness run sheet.yaml                # do it
run 20261219-232331
folder /work/harness/runs/20261219-232331
23:23:31 run started: /work/sheet.yaml (3 steps)
23:23:31 [greet] attempt 1 (command)
23:23:31 [greet]   $ echo hello
23:23:31 [greet]   exit 0, last line "hello"
23:23:31 [greet]   expect ok
23:23:31 [greet] ok
23:23:31 [build] attempt 1 (long_command)
23:23:31 [build]   launching job: ./job.sh run 2
23:23:31 [build]   job started, pid 1684002
23:23:32 [build]   job status pending: "STATUS running run-1684011"
23:23:33 [build]   job ended with exit 0
23:23:33 [build]   job status done: "STATUS done run-1684011"
23:23:33 [build]   expect ok
23:23:33 [build] ok
23:23:33 [edit-notes] attempt 1 (edit)
23:23:33 [edit-notes] ok
23:23:33 run ended: done
result: done, exit code 0, took 2.082s
$ harness status                        # the latest run, on one screen
$ harness tail                          # its events again
$ harness runs                          # all runs, newest first
```

If a step fails the run ends (`stopped` or `escalated`), the incident file says why, and after
you fixed the cause `harness resume <run-id>` continues at that step. Ctrl-C during a run stops
it cleanly and leaves it resumable; a long job that was started keeps running and is found again
by `resume`.

For a job that takes hours, start the run in the background and look at it when you like:

```console
$ harness run sheet.yaml --detach
run 20261219-103500
folder /work/harness/runs/20261219-103500
log /work/harness/runs/20261219-103500/harness-1.log
follow it with: harness tail -f 20261219-103500
$ harness status --json
```

## First run

1. **`examples/hello`:** copy it, run `harness run sheet.yaml --dry-run` (the plan, nothing
   runs), then `harness run sheet.yaml`. Three steps pass and the run ends `done`. Look at what
   it left: `harness status`, `harness tail`, and `harness report`, which prints the
   report and stores it as `report.md` in the run folder. The numbers are small (no model was
   asked) but the shape is the one every run has.
2. **`examples/flaky-project`:** a fake project that fails the way real ones did. Copy the folder
   (a run changes its state files, so do not run it in place), run `./reset.sh` in the copy, then
   `harness run sheet.yaml`. Its first step starts a job although the folder still says
   `STATUS done earlier-run`; the harness waits for the status of the new job. Its second step
   prints 400 lines and ends in `make check: FAIL`; the harness asks the (replayed) model, which
   names the known fix, and runs the step again. Its third step has a model that first answers in
   prose and looks in the wrong folder; the harness nudges it. Then `harness report`: the
   failures caught, the retry, the nudge and the tokens are all in the table, and the summary
   block at the end is what you paste into notes. The other sheets of that folder show one
   failure each and must end `escalated`, never `done` (each starts with a comment saying what
   to expect, and which `--config` to use).
3. **A real model:** `make smoke` needs Ollama at `127.0.0.1:11434`. It runs `hello` (no model)
   and `smoke.yaml` of the fake project, where only the triage step of the failed check uses
   the model (`gpt-oss:20b`, one call), then prints the report and exits non-zero if that run
   does not end `done`. It works on copies in a fresh folder under
   `~/.cache/local-harness-work/smoke.XXXXXX`, which it removes when it ends.

## Where the harness looks

- **Config:** `--config`, else `harness.toml` in the current directory, else next to the run
  sheet, else in the `--workspace` folder. The first that exists wins.
- **Workspace:** `workspace.root` of the config. `--workspace DIR` replaces it (and stands in
  for the config when `--workspace` is the only thing you know, for `status`, `tail` and `runs`
  need only the workspace). Commands run in `workspace.root` + `workspace.cwd`. Runs live in
  `<workspace>/harness/runs/<run-id>/`.
- `status`, `tail`, `runs` and `resume` find their config the same way (without a sheet, so
  `harness.toml` next to the sheet is not looked at: run them in the project folder or pass
  `--workspace`/`--config`).

## Commands

Global flags (before or after the command): `--workspace DIR`, `-v/--verbose` (debug log lines
on stderr; `--log-json` makes them JSON), `-V` (version). Human output goes to stdout, warnings
and logs to stderr.

### `harness run <sheet.yaml>`

| Flag | Meaning |
|---|---|
| `--config F` | the config file |
| `--var NAME=VALUE` | set or replace a variable of the sheet (`${name}`); repeatable |
| `--caller-var NAME=VALUE` | like `--var` for a caller that is not the sheet's owner (`harness mcp` uses it): the sheet must declare `NAME` in its `vars`, the value is at most 256 characters of letters, digits and `. _ / : = , + @ -` without a leading `-`, and a regex takes it literally. Repeatable |
| `--model NAME` | model name for this run, replacing `[model] name`. A `resume` of such a run needs the same `--model`, because the harness refuses a resume with a changed config |
| `--dry-run` | print the plan and run nothing; no run folder is made |
| `--detach` | run in the background: print the run id and return at once; the output goes to `<run>/harness-<n>.log` (one file per launch) |

`--dry-run` shows each step with its commands (variables filled in, values a step captures
shown as `${name}`), its `expect`, `timeout`, `retries`, `on_fail` and, for long jobs, `poll` and
`settle`, then warnings. A run with a `commit` step and no `[git] author` in the config warns that
commits use the default author `harness <harness@localhost>` (the same warning goes to stderr
at the start of a real run). A command the allowlist or the built-in denies would refuse is a
warning too, and `--dry-run` then exits 1.

While it runs, the command prints `run <id>` and `folder <path>`, then one line per event (step
start with its attempt, the command and its exit code, `expect` results, job status readings,
retries, the failure reason when a step ends, escalations). While a long job is awaited and
nothing new happened for 30 s it prints `waiting for the job (pid, running for ...)`. The last
line is `result: <status>, exit code N, took T`, followed by `, reason R`, `, incident PATH` and
`, report PATH` when there are any.

Exit codes:

| Code | Meaning |
|---|---|
| 0 | the run is `done`; also `--dry-run` and `--detach` when they worked |
| 1 | error: bad sheet, config or flags, a sheet the engine cannot run (a `report` step is "not supported yet"), a refused `--dry-run`, an internal error |
| 2 | a step failed and its `on_fail` is `stop` (status `stopped`); see the incident |
| 3 | a step failed and the run escalated (status `escalated`); see the incident |
| 4 | interrupted by SIGINT or SIGTERM; the run is not finished, `harness resume <id>` continues it |

### `harness status [<run-id>] [--json]`

One screen about a run (the latest if no id):

```text
run       20261219-103500  (/work/harness/runs/20261219-103500)
sheet     /work/sheet.yaml
status    waiting_job
step      2/3  full-run  long_command  attempt 1
job       pid 4242 alive, started 2m10s ago, phase running
status:   STATUS run=7 running
counters  attempts 2, retries 0, triage calls 0, judge round 0
time      started 2026-12-19 10:35:00, running for 2m15s
```

A run that waits for a judge's verdict has one more row, `judge`, naming the round, its folder
and the `harness resume` that goes on after the verdict.

A run that started a follow-up run (`apply_fixes` with `then`) has a `followup` row with its id,
and the follow-up run has a `parent` row; `--json` has `parent` and `followup` too.

A run that says `running` or `waiting_job` but that no harness process drives (it was
interrupted or killed) says so and names `harness resume`.

`--json` prints the same as an object; the names are stable, new fields may be added:

| Field | Meaning |
|---|---|
| `run_id`, `folder`, `sheet` | the run's id, folder and the sheet path |
| `status` | `starting` (no state yet), `running`, `waiting_job`, `escalated`, `stopped`, `done`, `failed` |
| `driven` | a harness process holds the run's lock; false for an interrupted run |
| `started_at`, `ended_at` | RFC 3339; `ended_at` only once the run ended |
| `elapsed_seconds` | age of the run, or its duration once it ended |
| `step` | current step: `index` (from 1), `total`, `id`, `kind`, `attempt`; absent when all steps passed |
| `job` | the long job awaited: `pid`, `alive`, `phase`, `elapsed_seconds`, `last_status` |
| `judge_wait` | the judge round the run waits for a verdict of: `round`, `folder`; absent otherwise |
| `counters` | sums over all steps: `attempts`, `retries`, `triage_calls`, `judge_round` |
| `last_incident` | newest incident: `path`, `reason` |

Exit code 0, or 1 when the run cannot be found.

### `harness tail [<run-id>] [-f]`

Prints the events of a run (the latest if no id) as the same lines `run` shows. With `-f` it keeps
following until the run ends (`run ended` line) or you press Ctrl-C (exit 0). A run that was
interrupted has no end, so `tail -f` of it waits for Ctrl-C.

### `harness report [<run-id>] [--json]`

Builds the report of a run (the latest if no id) from `state.json` and `events.jsonl`, writes it
as `report.md` in the run folder and prints it; `--json` prints the same numbers as JSON (the
field names are stable, new ones are added). The report is the same for every sheet and model,
so runs can be compared. It has:

| Part | What the numbers mean |
|---|---|
| header | sheet, result (status and reason), **unattended** (yes unless the run was resumed: a resume is a person or a script stepping in, after a crash, an escalation or a judge verdict; `unknown` when the journal is incomplete), start, wall time, the run it follows up and the follow-up it started |
| Steps | per step of the sheet, and per step of a known fix after it (kind `..., fix of <step>`; those are not counted among the steps reached or passed): kind, outcome after the last attempt (`ok`, `failed (reason)`, `running`), attempts, retries, triage calls, nudges, tokens in/out of its model calls, time (the sum of its attempts) |
| Failures caught | per failure type (the escalation reasons of `docs/runsheet.md`, with the sheet's own name from `report.failure_names`, e.g. `F3`): failed attempts, retries, triage calls, escalations, incident files. One failed attempt counts once, whatever came next |
| Model and time | **calls** are conversations with the model (a triage, an `edit_from_words`), **requests** the answers inside them, **nudges** the reminders to call `finish_step`; tokens as the server counted them (prompt, completion); model time against job time, as shares of the wall time. They need not add up to it: the harness's own work and waiting are in neither |
| Judge and fixes | judge rounds with their verdicts, fix lists applied and their edits |
| Summary block | about ten Markdown lines, the same shape for every run, to paste into research notes |

A run that has not ended is reported as it stands, with a line saying so (and the wall time up
to now); build it again later. The engine writes `report.md` itself when a run ends (done,
escalated or stopped), so a finished run always has one. `harness report` saves `report.md` only when no harness holds the run's lock; against a live run
it prints the report marked "live, not saved". Texts that came from commands, models or sheets
are shown as cut code spans, so they cannot change the report's structure; `--json` writes
control and bidi characters as `\uXXXX`. If the journal has unreadable lines, is missing or empty, is longer than the 64 MiB the report reads, or lacks the end of a finished run, the report
says so and its counts read `≥ N`. Long lists are capped (500 steps, 100 incidents, 50 verdicts,
64 failure types; of the verdicts the first 49 and the latest) and say `+N more`; the totals stay exact, and the summary block says what was left out. The sheet's failure names (`report.failure_names`, at most 64) are read, without validating the sheet,
only when the sheet lies inside the workspace; otherwise a note says they are missing. Exit
code 0, or 1 when the run cannot be found.

### `harness resume <run-id> [--config F] [--model NAME] [--detach]`

Continues a run that was interrupted (exit 4), `stopped` or `escalated`: it re-attaches to the
long job the run recorded, or runs the current step again from its start, and prints only the new
events, then the result line like `run`. It uses the sheet file and variables the run
recorded, and refuses, with exit 1 and a clear message, when

- the run is `done` or `failed` (start a new run instead),
- the sheet file changed since the run started,
- the config changed (a different `--model` counts),
- another harness process drives the run (`locked by another harness process`).

`--detach` continues the run in the background, like `run --detach`: it prints the run id, the
folder and the log (`<run>/harness-<n>.log`) and returns. The parent cannot see the child take
over (the run has a state already), so it makes the refusals itself, before it starts anything: a
finished run, a changed sheet or config, and a run another process drives are errors with exit 1
and no background process. A resume that is started is confirmed with `status`, not by this
command. The parent only waits one second for a crash: a child that ends sooner with a failure is
reported as "exited early" with its log.

### `harness verdict <run-id> pass|fail [--round N] [--fixes FILE] [--reason TEXT] [--config F]`

Hands in the verdict for the judge round a run waits for (judge mode `stop`, see
[runsheet.md](runsheet.md), kind `judge`). `pass` writes `APPROVED`, `fail` writes `CHANGES
REQUIRED`, into `verdict.md` of the verdict folder (the round folder, unless `judge.verdict_dir` says
otherwise, see [config.md](config.md)); `--reason` adds text below it. `--fixes`
(`-` reads standard input) is the `fixes.json` that goes with a `fail`. The fix list is checked
first, with the same rules as when the run reads it: a list that is not valid, too long or too
big is refused with exit 1 and nothing is written. A `pass` takes no fix list. Writing the two
files into the folder by hand does the same without the check. The command does not resume the
run: continue with `harness resume <run-id>`. `--round N` says which judge round the verdict is for; it is refused if the run waits for another (default: not checked). It fails when the run does not wait for a verdict
or another process drives it.

A run that waits for a verdict ends with exit code 3, reason `awaiting_verdict`:

```console
$ harness run sheet.yaml
...
result: escalated, exit code 3, took 41ms, reason awaiting_verdict, incident /work/harness/runs/20261220-101500/incidents/01-judge-1.md
waiting for a verdict in /work/harness/runs/20261220-101500/judge/round-1
read /work/harness/runs/20261220-101500/judge/round-1/request.md, then hand in the verdict with: harness verdict 20261220-101500 pass|fail [--fixes fixes.json]
and continue with: harness resume 20261220-101500
$ harness verdict 20261220-101500 fail --fixes fixes.json --reason "title"
$ harness resume 20261220-101500
```

### `harness runs`

One line per run, newest first: id, status (`running (no process)` marks one nobody drives),
sheet file, start time, duration.

### `harness sandbox check|build|clean`

The commands that look after the podman sandbox (`[sandbox]` in `docs/config.md`, design.md
section 14). The sandbox is **not complete yet** and `mode` defaults to `off`.

- `harness sandbox check [<sheet.yaml>] [--config F]`: lists what podman and this machine
  offer (podman and its version, rootless, cgroup v2, the `cpu memory pids` controllers
  delegated to you, `pasta`), the configured images with their ids, and, with a sheet, a
  table of what each step would get (container or host, image, network, memory, pids, CPUs).
  Exit code 1 when something the configuration needs is missing; it never installs anything.
- `harness sandbox build [--config F] [--base]`: builds the image `[sandbox] containerfile`
  names, or the base image shipped in the binary (`images/base/Containerfile`: bash, GNU
  coreutils, git and CA certificates on Alpine), and tags it `<repo>:<hash of the file>` and
  `<repo>:latest`. The base is `localhost/harness-base`, a project's is
  `localhost/harness-<workspace folder>`. This is the one command that downloads (the
  Containerfile's `FROM` image and its packages); a run never pulls or builds. Run it once
  before the first run with `mode = "on"`; `--base` builds the base even when the config has
  a containerfile (a project's file is usually `FROM` the base).
- `harness sandbox clean [--config F]`: removes the containers that runs of this workspace
  left behind (a crash, a failed removal), by the ids their `state.json` recorded, for runs
  nobody drives right now (a run with a live lock is skipped), and clears the records. A
  container that no state records is never touched, whatever its labels say.

### `harness mcp`

Serves the harness to an MCP client over standard input and output (a "stdio" server), so a
coordinator can start runs, follow them and hand in judge verdicts. It works in the workspace
of `--workspace`, or of the `harness.toml` in the current directory, and ends when the client
closes its end. It needs a `harness.toml` that loads: without one it exits at once with an error,
rather than looking again at each call. Standard output is the protocol; logs and warnings go to
standard error.

| Tool | Arguments | What it does |
|---|---|---|
| `run` | `sheet` (path inside the workspace), `vars` (name to value, at most 32) | starts the sheet in a background process (like `run --detach`) and answers at once with `run_id`, `folder` and `log` |
| `status` | `run_id` (default: the latest run) | the fields of `status --json` (listed under `harness status`) |
| `list_runs` | `limit` (0 or none: 20, at most 100) | the newest runs: id, status, whether a process drives it, sheet, start, age |
| `resume` | `run_id` | continues a stopped, escalated or interrupted run in the background (like `resume --detach`); the refusals of `resume` come back as the error; it waits about a second for the process to start, and `status` confirms that it runs |
| `report` | `run_id` (default: the latest run) | the run's report (as `harness report`), capped; the summary block and the path of `report.md` if it is long |
| `submit_verdict` | `run_id`, `round` (the judge round the verdict is for, as `status` shows it), `verdict` (`APPROVED` or `CHANGES REQUIRED`), optional `reasons`, optional `fixes` (the text of a `fixes.json`, only with `CHANGES REQUIRED`) | hands in the verdict for the judge round a run waits for (`status` shows `judge_wait`; judge mode `stop`), like `harness verdict`, then continues the run in the background (waits about a second, then `status` confirms) |

A tool that cannot do what was asked answers with an error that says what to do. `run` starts
only sheets the owner lists in `[mcp] sheets` of `harness.toml` (globs relative to the workspace;
none listed means `run` is refused), inside the workspace and outside its deny list; the config is the project's own and cannot
be chosen by the client.

Register it with an MCP client by giving it the command. For Claude Code:

```bash
claude mcp add harness -- harness mcp --workspace /path/to/workspace
```

Any other client takes the same command in its server list, for example (a JSON config of the
common `mcpServers` form):

```json
{"mcpServers": {"harness": {"command": "harness", "args": ["--workspace", "/path/to/workspace", "mcp"]}}}
```

Global flags such as `--workspace` may stand before or after `mcp`.

## The run folder

`<workspace>/harness/runs/<run-id>/` (the id is the start time, `YYYYMMDD-HHMMSS`, with `-2`,
`-3` if two runs start in the same second):

| Path | What |
|---|---|
| `state.json` | where the run is: status, current step, counters, the job it waits for. Written atomically after every change; `resume` starts from it |
| `events.jsonl` | one JSON object per event, in order; what `tail` prints |
| `outputs/<step>-<attempt>.log` | the full output of a command, or of a job's wrapper; for a command in a container the plain text decoded from the container's log (0600) |
| `outputs/<step>-<attempt>.exit` | a long job's exit code and end time |
| `incidents/<n>-<step>.md` | why a run stopped or escalated: step, command, reason, capped output |
| `harness-<n>.log` | the output of a `--detach`ed run; a run that is launched again (a follow-up that died at start) gets the next free number |
| `lock` | held by the process that drives the run |
| `model/<step>-<n>.json` | one model call: the tool definitions, the whole conversation (system prompt, every message and tool call), tokens and timings per answer, the model's name, digest and chat template if the server tells, nudges and the outcome. Kept as future training data |
| `judge/round-<n>/` | one judge round: `request.md` (what the judge decides), and, unless `judge.verdict_dir` moves them, `verdict.md` and `fixes.json` |
| `fixes/round-<n>/` | the transaction of an `apply_fixes` step: `txn.json` (how far it got) and `backup/` (the original of every file it may change; the folder to look in after a `recovery_required` escalation) |
| `report.md` | the report: `harness report` builds it; see `harness report` |
