# Run sheet reference

A run sheet is a YAML file with a name, optional variables and a list of steps. The harness runs
the steps in order. A step succeeds only when its `expect` (or, for `edit`, its work) really
holds; nothing else marks it done. Unknown fields are errors, and every problem found is
reported at once, with the step and the field.

```yaml
name: nightly-build
vars: {target: site}
steps:
  - id: tests
    kind: command
    command: make check
    expect: {last_line: '^OK$'}
    on_fail: escalate
```

A field a kind does not use (`command` on an `edit`) is an error: it would never be looked at.
Kinds marked **planned** parse and validate, but the engine does not run them yet: `harness run`
fails at the start with `kind <kind> is not supported yet` and makes no run folder.

After a failed step the harness asks the model once (per step, `limits.triage`) what to do:
run the step again, apply one of the step's `known_fixes`, or hand the step to a person. The
model never decides that a step passed: only `expect` does. See `[model]` in
[config.md](config.md).

## The sheet

| Field | Meaning |
|---|---|
| `name` | required; names the sheet in output |
| `vars` | map of variables for `${name}`; `--var name=value` replaces one |
| `report` | options for `report.md` (planned); see below |
| `steps` | required; at least one step |

`report` has one field: `failure_names` maps a failure type (`expect_failed`,
`stale_or_not_fresh`, `timeout`, `killed`, `limit`, `check_failed`, `refused`, `capture_failed`,
`edit_failed`, `commit_failed`, `job_failed`, `status_unreliable`, `resource_limit`, `sandbox_unavailable`, `sandbox_unconfirmed`, `no_finish_step`,
`invalid_answer`, `awaiting_verdict`, `judge_failed`, `judge_rejected`, `judge_rounds_exhausted`, `fixes_not_applied`, `recovery_required`) to the sheet's own name, e.g. `expect_failed: F3`.

## Variables

`${name}` in any text field of a step is replaced by a sheet variable, a `--var` value, or a value
an earlier step captured (`capture`). A name that does not exist, or that a *later* step
captures, is an error when the sheet is loaded. `$$` is a literal `$`; any other `$` (a regex
anchor) stays as it is. Values from `vars` and `--var` are inserted as written, also into
regexes; captured values are quoted when they go into a regex, since they come from program
output. So are the values an MCP caller gives (`harness mcp`'s `run`, the hidden `--caller-var`):
a caller may only set a name the sheet declares in `vars`, so write the defaults of the
variables a coordinator may change.

## Fields of every step

| Field | Meaning |
|---|---|
| `id` | required, unique; 1-64 letters, digits, `_`, `-` (it names files in the run folder) |
| `title` | free text for people |
| `kind` | one of the kinds below |
| `on_fail` | what happens when the step fails and its retries are used up: `stop` (default; the run ends `stopped`, exit 2), `retry` (needs `retries` greater than 0; once they are used up the run escalates), `escalate` (the run ends `escalated`, exit 3) |
| `retries` | how many times a failed step is run again when `on_fail` is `retry` (default 0) |
| `timeout` | how long the step may take: `90s`, `5m`, `3h`. Default 10m, for `long_command` 3h |
| `model_tools` | the MCP tools a model may call in this step, as `<server>.<tool>` with the server named in `[[mcp.servers]]` of `harness.toml` (`docs/config.md`); exact names, no wildcards. The model of a failed step's triage and the model of an `edit_from_words` step are offered exactly these besides their own tools; no other step calls a model. A name whose server is not in the config is refused when the run starts, and so are two names of one step that the model would see as the same, or one that is too long (below). The model sees a tool as `<server>__<tool>` (characters other than letters, digits, `_` and `-` become `_`; at most 64 characters in all), because the model APIs accept no dot in a function name; the `mcp_call` events carry that name. A server that cannot be started, or has no such tool, leaves it out of that call (a `warning` event says so). Arguments are checked against the tool's input schema before the call, and the answer is untrusted text, escaped and capped like command output |
| `known_fixes` | map of fix id to a list of `command` or `edit` steps the model's triage may apply: it names the id, the harness runs the steps, then the failed step runs again. Ids are lowercase letters, digits, `_`, `-`. The model is told each fix in one line, so give the ids meaningful names |
| `capture` | map of variable name to a regex with exactly one group; the first matching line of the step's output sets the variable for later steps. A pattern that matches nothing fails the step (`capture_failed`). Only for `command` and `long_command` |

Every failed step writes an incident file (`incidents/<n>-<step>.md`) before the run stops or
escalates.

## `expect`

The checks on a command's result; all that are given must pass. Without an `expect` the exit code
must be 0.

| Field | Meaning |
|---|---|
| `exit_code` | the exit code that counts as success (default 0) |
| `last_line` | regex the last non-blank line of the output must match |
| `output_empty` | true: the output holds only whitespace |
| `contains` | regex, or a list of regexes; each must match some line |
| `not_contains` | regex, or a list; none may match any line |
| `files` | list of file checks (below) |

Each entry of `files` has `path` (relative to the working directory, inside the workspace) and
`contains` / `not_contains` as above, matched against the file's lines.

```yaml
expect:
  exit_code: 0
  last_line: '^OK$'
  not_contains: ['^FAIL', 'panic:']
  files:
    - {path: out/report.txt, contains: 'all passed'}
```

## Kinds

### `command`

Runs one command (no shell: words split on blanks, quotes allowed, no pipes or `$`) and checks
`expect`. The command must be allowed by the config (`[commands] allow`).

| Field | Meaning |
|---|---|
| `command` | required |
| `expect` | see above |
| `sandbox` | `off` runs this step on the host even when `[sandbox] mode` is `on`; reported in the run's events. The only value |
| `image` | a local image for this step (a special toolchain), in place of `[sandbox] image` |
| `network` | `none`, `pasta` or `host`, in place of `[sandbox] network` |
| `devices` | devices (`/dev/...`) bound into this step's container, added to `[sandbox] devices` |
| `memory_max`, `pids_max`, `cpus` | this step's limits, in place of the `[sandbox]` ones; `memory_max` is a size like `2G` |

With `[sandbox] mode = "on"` the step runs in a container of its own (design.md section 14) and
the last four rows apply; with the sandbox off they are accepted and unused. A step that
exceeds its memory limit, or whose log passes `[sandbox] log_max`, fails as `resource_limit`;
one whose container cannot be started or limited as asked fails as `sandbox_unavailable`.
One whose container may still run, because its end could not be confirmed, stops the run at once
as `sandbox_unconfirmed` (no retry, triage or fix, whatever `on_fail` says); `harness resume`
deals with the container first.
`long_command` steps do not run in a container yet.

```yaml
- id: build
  kind: command
  command: make build
  expect: {last_line: 'built'}
```

### `long_command`

Starts a command that may run for hours, waits for it and reads a separate status command to know
how it is doing. The job survives the harness: after a crash or Ctrl-C, `harness resume` finds it
again. The step is done when the status's last line matches `done` and the job ended with an
exit that satisfies `expect`.

| Field | Meaning |
|---|---|
| `command` | required; starts the job |
| `status` | required; a command whose output tells how the job is doing |
| `done` | required; regex the status output's last line must match for success |
| `fail` | regex or list; a status line matching one of them fails the step (per line) |
| `status_id` | regex with one group: the job's id in the status's last line |
| `fresh` | true: only a status with an id that is new since before the start counts (needs `status_id`); this keeps the status of an older run from passing for this one |
| `poll` | how often `status` runs (default 5m) |
| `settle` | how long after the job ended the status may still change before a missing `done` fails the step (default 1m) |
| `expect` | checks on the job's own output and exit code |

```yaml
- id: full-run
  kind: long_command
  command: scripts/runner ${target} all --full
  status: scripts/runner ${target} status
  status_id: '^STATUS run=(\S+)'
  fresh: true
  done: '^STATUS run=\S+ mode=full 11/11 ok; next: done$'
  fail: ['^STATUS run=\S+ STALE', '^\S+ +FAIL']
  poll: 5m
  timeout: 3h
```

### `edit`

Replaces one text in one file, exactly; `old` must occur exactly once. Optionally runs a command to
verify the result.

| Field | Meaning |
|---|---|
| `file` | required; path inside the workspace |
| `old` | required; the text to replace (exactly one occurrence) |
| `new` | the replacement (may be empty) |
| `verify` | `command` (required) and `expect` to run after the edit |

```yaml
- id: bump
  kind: edit
  file: version.txt
  old: '1.2.3'
  new: '1.2.4'
  verify: {command: 'cat version.txt', expect: {last_line: '1\.2\.4'}}
```

### `commit`

Commits exactly the named files with a fixed message, using the identity of `[git] author` in the
config (without it, `harness <harness@localhost>`; `--dry-run` warns about that). It never
commits other files and fails if a named file already has staged changes.

| Field | Meaning |
|---|---|
| `files` | required; the files to commit |
| `message` | required |

```yaml
- id: save
  kind: commit
  files: [version.txt]
  message: Bump the version
```

### `edit_from_words`

A model makes an edit described in words, then `verify` checks it. The model gets the
instruction and the anchor, and two tools, `read_excerpt` and `edit`, that work only on the
listed `files` (inside the workspace, not denied, no symlinks). `edit` needs the old text exactly
once. The model's own report is not believed: the step passes if `verify` passes, so `verify`
is required (a sheet without it does not load). The model is offered `done` and `escalate`.

| Field | Meaning |
|---|---|
| `instruction` | required; what to change |
| `files` | required; the files the model may read and edit |
| `anchor` | text near the place to change; the model is told to look for it |
| `verify` | required; `command` and `expect`, as for `edit` |

The step fails with `edit_failed` when the model gives up or the model cannot be reached,
`no_finish_step` or `invalid_answer` when it does not end with a valid answer after
`limits.nudges` reminders, and `limit` when it asks for more than `limits.tool_rounds` rounds
or `limits.tool_calls` calls. The model call may take as long as the step's `timeout`. Then the usual rules apply (`retries`, triage, `on_fail`). Edits already made stay.

```yaml
- id: retitle
  kind: edit_from_words
  instruction: Change the title from "draft" to "final".
  anchor: 'Title:'
  files: [page.txt]
  verify:
    command: cat page.txt
    expect: {contains: '^Title: final$'}
```

See `examples/triage` for a runnable sheet with a replay model.

### `judge`

Builds a packet and gets a verdict on it: from a person or a tool (judge mode `stop`, the
default) or from the judge command of the config (mode `call`, see [config.md](config.md)).

| Field | Meaning |
|---|---|
| `packet` | required; a `command` (that produces the packet) with its `expect` |
| `packet_path` | required; the file or folder the packet command makes, the judge is handed this path |
| `checks` | list of file checks (`path`, `contains`, `not_contains`) on the packet, for example the PASS lines of its summary |

A judge **round** is one pass through this step:

1. The `packet` command runs and its `expect` must pass; then `checks` look into the packet's
   summary for the lines that must be there. A packet command may print `OK` although a check
   inside it failed, so the `OK` alone proves nothing. If either fails the run **escalates**
   (exit 3), whatever the step's `on_fail`: a judge step is never retried, never stopped quietly
   and never triaged.
2. The round gets a folder, `<run>/judge/round-<n>/`, with `request.md`: the packet's path, the
   end of each checked file and what to decide. The round counts against
   `limits.judge_rounds`; a step that would start a round beyond it escalates as
   `judge_rounds_exhausted`.
3. Mode `stop`: the run ends as `escalated` (exit 3, reason `awaiting_verdict`) and `harness
   status` says `waiting for a verdict in <folder>; then harness resume <id>`. The folder is
   the round folder, or `judge.verdict_dir` of the config (for example `{packet}`, where the
   judge answers next to the packet it was handed). The verdict is handed in with `harness
   verdict <id> pass|fail [--fixes F]`, or by writing the files below into that folder. `harness resume <id>` then reads it; a resume without a verdict waits
   again, and does not build the packet a second time.
   Mode `call`: the harness runs `judge.command` with the packet path, the round number, the
   run id and the verdict folder (`{packet}`, `{round}`, `{run}`, `{verdict_dir}`), and reads
   what it wrote. A command that fails, times out or is not allowed escalates as
   `judge_failed` (or `timeout`, `refused`), and so does one that writes no verdict.
4. The verdict is `verdict.md` in the verdict folder. Its first line is `APPROVED` or `CHANGES
   REQUIRED` (any case), the rest is free text for people. `fixes.json` (format below) comes
   with `CHANGES REQUIRED`; an approval ignores it. The files are read through the same path
   guard as every file, but a symlink is refused, also one to a file in the workspace, and so
   is a file with a second hard link; the read has a size cap. An unusable one (any other first line, an invalid
   fix list) is `judge_failed`; in mode `stop` the run keeps waiting, so the file can be
   corrected and the run resumed.

| Verdict | What happens |
|---|---|
| `APPROVED` | the step passes; the next `apply_fixes` step has nothing to apply. A `fixes.json` beside it is ignored and a `warning` event says so |
| `CHANGES REQUIRED` with a valid `fixes.json` | the step passes and the list is kept for the next `apply_fixes` step; until it is applied no new round starts and the run cannot end `done`: it escalates as `fixes_not_applied` |
| `CHANGES REQUIRED` without `fixes.json` | escalates as `judge_rejected`; resuming starts a new round |

Several rounds are several judge steps in the sheet (a judge, its `apply_fixes`, a judge again;
see `examples/judge`), or a resume after an escalation. The round number lives in `state.json`
(`harness status` shows it) and each round has its own folder.

### `apply_fixes`

Applies the fix list a judge returned: the exact edits, the edits the model makes from words,
the checks, and one commit of the files that really changed.

| Field | Meaning |
|---|---|
| `fixes` | path of a `fixes.json`; empty (the usual case) means the fix list of the last judge verdict, and a step with no fix list to apply passes without doing anything |
| `verify` | a `command` with its `expect`, run after all edits; if it fails everything is undone |
| `commit_message` | the commit message if the fix list brings none (default `Apply the judge's fixes`); the harness adds a trailer line `Harness-Run: <run id> round <n>` |
| `then` | path of a follow-up run sheet: after the commit it starts as a **new run** in the background, linked to this one (`parent` and `followup` in both states, shown by `harness status`). This run ends `done` and its result line names the follow-up run. The step must be the last one, and the sheet must load, which is checked before anything changes. The follow-up counts the judge rounds of this run too, so `limits.judge_rounds` holds for the whole chain, and it is a good place for the run that needs a `STALE` status to become fresh after the commit |

What happens, in order:

1. All `edit` steps of the list are checked together, all or none: every `old` must occur exactly
   once in its file (after the edits before it on the same file), and every path must pass the
   checks of an `edit` step plus the protected paths below. If one does not fit, no file is
   touched and the step fails as `edit_failed`, naming the edit by number.
2. The originals of all files the list may touch are copied into the run folder
   (`fixes/round-<n>/backup/`), then the exact edits are written.
3. Each `edit_from_words` step of the list runs through the model with its own `verify`, like
   the sheet's kind of that name (needs a model in the config).
4. The step's own `verify` runs.
5. **One commit** of exactly the files whose content differs from the original in the end. A file
   whose edits cancel out is not committed; if nothing changed there is no commit. The workspace
   must be a git repository.

If anything after step 2 fails (a `verify`, the model, the commit), every file is put back from
its backup, so a retry or a person starts from the files as they were. If the harness dies in
the middle, `harness resume` does the same first: it puts the files back (or, if the commit was
made, goes on from it) and runs the step again. Files that cannot be put back make the step fail
as `recovery_required`: it is never retried or triaged, the incident names the backup folder,
and `harness resume` tries again once you fixed the cause. Unlike the sheet, a fix list is not
trusted, so these paths are refused: any path with a `.git` component, the workspace's
`harness/` folder, `harness.toml`, the run sheet and the sheets `then` starts, the fix list and
the verdict files. Details: [design.md](design.md) §5 and §7.

#### `fixes.json`

The judge's fix list is a JSON file from outside the harness, so it is checked strictly where
it matters and ignored where it does not: fields the harness does not know are ignored, a
missing or wrong-typed required field rejects the whole file, and nothing is applied then. It is
a list of run-sheet steps, of the kinds `edit` (an exact replacement) and `edit_from_words`, in
the same format, and an optional commit message:

```json
{"steps": [
  {"id": "typo", "kind": "edit", "file": "docs/widget.md", "old": "teh", "new": "the"},
  {"id": "debug", "kind": "edit", "file": "src/main.go", "old": "debug := true\n", "new": ""},
  {"id": "rename", "kind": "edit_from_words", "instruction": "Rename the widget in the intro",
   "files": ["docs/intro.md"], "verify": {"command": "make check", "expect": {"last_line": "^OK$"}}}
], "commit_message": "Fix the typos the judge found"}
```

| Field | Meaning |
|---|---|
| `steps` | required; 1 to `limits.fixes_per_round` steps, each with an `id` (1-64 letters, digits, `_`, `-`; unique) |
| `commit_message` | optional, at most 1000 bytes; it wins over the step's `commit_message` |
| `kind` | `edit` or `edit_from_words`; any other kind is refused |
| `edit`: `file`, `old`, `new` | `file` is a path in the workspace, relative to the working directory; `old` is required, not empty, and occurs exactly once; `new` is required, may be empty (deletes `old`) and differs from `old` |
| `edit_from_words`: `instruction`, `files`, `anchor`, `verify` | as in the run sheet; `verify` is required |
| `verify` | on an `edit`, optional; a command that must match the `commands.allow` list like any other |

`on_fail`, `retries` and `timeout` of a step are ignored (the `apply_fixes` step's apply), and
`known_fixes`, `capture` and `model_tools` are refused. Variables (`${x}`) are not expanded in a
fix list. A fix list in the old `{"edits": [...]}` format is rejected: write each edit as a step
of kind `edit`.

### `report` (planned)

Writes `report.md` from the run's events.

| Field | Meaning |
|---|---|
| `summary` | true: add a short model-written summary |
