# Design

How the harness is built and why. The requirements come from the DK2 spec
(`~/Games/Heroic/Dungeon Keeper 2/docs/local-harness-spec.md`, R1-R16, acceptance tests §6);
this file is the inside. Living document: update it in the same commit as the change it
describes. Decisions and what we learned go into [learning-log.md](learning-log.md).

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

| What | Where | Example (DK2) |
|---|---|---|
| Steps, commands, expected output | run sheet YAML (R1) | `examples/dk2/imp-run.yaml` |
| Allowed commands, workspace, model, limits, judge, MCP servers | `harness.toml` (R13) | `examples/dk2/harness.toml` |
| Fix lists from a judge | `fixes.json` (R9) | `examples/dk2/fix-1.json` |

If a feature only makes sense for one project, it becomes a field in the run sheet or the
config, not a code path (for example the packet's `SUMMARY.md` checks are `contains` patterns
on a file, not DK2 code).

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
| `cmd/harness` | CLI (R14), Kong |

Dependencies point downwards: `cmd` → `engine`/`mcpserver` → `agent` → `model`/`tools`/`mcpclient`
→ `execx`/`rundir`/`expect`/`capout` → `config`/`runsheet`. Libraries: Kong (CLI), zerolog (logs),
`gopkg.in/yaml.v3`, `github.com/BurntSushi/toml`, `github.com/modelcontextprotocol/go-sdk`.

## 4. Run sheet (R1)

```yaml
name: imp-full-run
vars: {creature: imp}               # ${creature} in commands and patterns
steps:
  - id: tests
    title: Unit tests
    kind: command
    command: make check
    expect: {last_line: '^OK$'}
    on_fail: escalate
  - id: full-run
    kind: long_command
    command: scripts/creature ${creature} all --full
    status: scripts/creature ${creature} status
    status_id: '^STATUS run=(\S+)'   # optional: the job's id in the status line
    fresh: true                      # done only for an id not seen before the start (F1, F2)
    done: '^STATUS run=\S+ mode=full 11/11 ok; next: done$'
    fail: ['^STATUS run=\S+ STALE', '^\S+ +FAIL']
    poll: 5m
    timeout: 3h
    on_fail: escalate
```

Common step fields: `id`, `title`, `kind`, `on_fail` (`stop`|`retry`|`escalate`, default
`stop`), `retries` (0), `timeout` (default 10m; 3h max for `long_command` unless set),
`model_tools` (allowlist of MCP tools for model calls in this step).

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
- **Long jobs:** started with `setsid`, stdin `/dev/null`, stdout/stderr to
  `outputs/<step>.log`. The PID and start time go into `state.json` at once. Waiting is
  event-based: `Wait()` on the child while the harness lives; after a resume, a PID liveness
  check (`kill(pid, 0)` plus `/proc/<pid>/stat` start time to rule out PID reuse) every few
  seconds. The `status` command runs every `poll` interval and once when the process exits.
  The model is never called while waiting.
- **Fresh results (F1/F2):** with `fresh: true`, the harness reads `status_id` before starting
  and accepts `done` only for a different id.
- **Escalation:** writes `incidents/<n>-<step>.md` (step, command, capped output, the model's
  notes), records an event, then either stops (exit code 3, `state=escalated`) or, with judge
  mode `call`, runs the judge.
- **Resume:** `harness resume <id>` loads `state.json`, re-attaches to a running job or
  re-runs the current step from its start. A finished run is never resumed; running a sheet
  again makes a new run id.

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
  (training data for DK-54).
- Clients: `api = "ollama"` uses `POST /api/chat` with `tools`, `stream: false`,
  `options.num_ctx`; `api = "openai"` uses `/v1/chat/completions`. Both map to one internal
  message/tool-call type. Tests use a replay client that plays back recorded answers.

## 7. Safety (R5, R15)

- Commands are split into argv (simple quoting, no shell, no `|;&<>$\``) and must match an
  allowlist prefix in `harness.toml` (`[commands] allow = [["make","check"], ["scripts/creature"], ...]`).
  `git push`, network tools and `rm` are rejected even if a prefix would match.
- All file paths (edits, excerpts, run folder) must resolve inside `workspace.root`;
  `workspace.deny` lists extra forbidden paths (the DK2 game folder).
- The harness never installs software and never pushes.

## 8. MCP (R16)

- **Client:** `[[mcp.servers]]` in `harness.toml` (`name`, `command` + `args` for stdio, or
  `url` for streamable HTTP). Tools are named `<server>.<tool>` for the model and offered only
  when the step's `model_tools` lists them. Results are capped like any output.
- **Server:** `harness mcp` (stdio) offers `run`, `status`, `resume`, `report`,
  `submit_verdict`, `list_runs`. `run` starts the engine in a detached `harness run` process
  and returns the run id at once. `submit_verdict` writes `verdict.md` and `fixes.json` into the
  run's judge folder and resumes a run that waits in judge mode `stop`.

## 9. Observability (R10, R11, R14)

`<workspace>/harness/runs/<YYYYMMDD-HHMMSS>/`: `state.json`, `events.jsonl`,
`outputs/<step>.log`, `model/<step>-<n>.json`, `incidents/`, `judge/`, `report.md`.
`harness status` shows one screen; `harness tail` follows the events; `harness report`
rebuilds `report.md` (steps, nudges, triage calls, escalations per failure type, tokens, model
time against job time, unattended yes/no, and a block to paste into `hybrid-poc.md`).

## 10. Exit codes

`0` done, `1` error (bad sheet, config, internal), `2` step failed with `on_fail: stop`,
`3` escalated (waits for a person or a verdict).
