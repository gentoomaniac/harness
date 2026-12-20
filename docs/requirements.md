# Requirements

What the harness must do (the "what"); [design.md](design.md) and
[architecture.md](architecture.md) describe how. Requirement numbers (R1-R24) and acceptance
tests (AT 1-18) are referenced throughout the docs and the code.

## 1. Goal

Get the most out of a local model as the **executor** in a split of roles. Local means any size
the machine can run: a 7B model on a laptop, gpt-oss:20b on a 16 GB GPU today, a 70B or larger
model where the hardware allows. How much the model is trusted with grows with its size (R24):
- **The executor** (local model) runs a project's scripted steps, applies small fixes and hands
  results on.
- **The judge** (a stronger cloud model or a person) reviews and decides.
- **The user** gives feedback and approves.

**Main design rule:** the harness owns the process and does everything a script can do: it runs
commands, waits, checks results, applies exact edits, counts limits and escalates. The model is
called only where judgement in small doses is needed (R2). **Measure of success:** a project's
full run and a fix round complete unattended, with no false "done", and every deviation is
caught by the harness rather than by a human.

## 2. Environment

| Part | Value |
|---|---|
| Model server | Ollama in a container on the host, `http://127.0.0.1:11434` (native `/api/chat` with tools, and OpenAI-compatible `/v1`), 32k context |
| Models | `gpt-oss:20b` (fits a 16 GB GPU), the default and the target of live tests; `qwen2.5:14b`, `llama3.1` (8B) and `qwen2.5:7b-instruct` for comparison and quick smoke tests; larger local models where a machine can run them (R24) |
| Baseline agent | a general coding agent (opencode) run one-shot, the comparison point for R11 |
| Project runner | a project script with stages, a `status` command and a packet command; a full run takes 20 minutes to 2 hours and is started detached |

**What a typical project runner prints** (the last line of output; non-zero exit on failure).
These shapes drove the requirements; the harness itself knows none of them, they are patterns
in a run sheet:

| Command | Success | Failure and other states |
|---|---|---|
| a stage, `all` | `OK stage=…` / `OK run=<id> mode=full stages=11/11` | `FAIL stage=… reason=…`, `FAIL already running …`, `INCOMPLETE …` |
| `status` | `STATUS run=<id> mode=full 11/11 ok; next: done` | `… n/11 ok; next: <stage>`, `STATUS run=<id> STALE code changed since this run`, `… next: no run`; per-stage lines `OK`, `FAIL`, `RUNNING`, `FAIL stale`, `-` |
| packet | `OK … missing=[]` | `FAIL packet run not complete …`, `FAIL packet run is stale …` |
| `make check` | a bare `OK` | `FAILED (failures=n)`, then `make: *** … Error` |
| `git status --short` | **no output** | any output |

## 3. Failures seen with a general agent (the evidence)

A proof of concept ran gpt-oss:20b through a one-shot general agent on a real multi-stage
project. It executed commands and exact edits well, but failed on process:

| # | What happened | Root cause | Prevented by |
|---|---|---|---|
| F1 | Saw a stale `11/11 ok` from an earlier run, skipped 6 steps, reported success | trusts any status line | R1, R3 (the harness decides order and success) |
| F2 | After a correct fix commit, skipped the new run because status said `done` | same | R1, R3, R4 (the run id must be new) |
| F3 | Reported "all done" although the packet said `make check: FAIL` | reads results uncritically | R3, R8 |
| F4 | Opened a 400-line log, wrote "(Continue output in the next reply.)", and the session ended | long output; one-shot agent | R5 (capped output), R6 (continue) |
| F5 | Polled with `sleep` loops and wandered off | the model does the waiting | R4 |
| F6 | Said a file was missing when it existed (searched the wrong folder) | free file browsing | R5 |
| ✓ | Edited 4 files exactly from replace-this-with-that text, with grep checks and a commit | — | R9 keeps exact edits; R2 keeps edits from words for the model |

## 4. Requirements

### R1. Run sheets are data
A run sheet is a YAML file: a list of steps, run in order by the harness. Every step has `id`,
`title`, `kind`, `on_fail` (`stop`, `retry` or `escalate`), `retries` (default 0) and `timeout`.

| Kind | What the harness does | Model involved? |
|---|---|---|
| `command` | runs the command, checks `expect` | only on failure (triage, R2) |
| `long_command` | starts it detached, waits on `status` (R4), checks `expect` | only on failure |
| `edit` | applies an exact old-to-new replacement, runs `verify` | no |
| `edit_from_words` | gives the model the instruction, the named file excerpt and the edit tool; then runs `verify` | yes |
| `report` | writes the run report from the log (R10) | optional short summary |
| `judge` | builds the packet, calls the judge (R8), stores the verdict and `fixes.json` | no (the judge) |

`expect` matches the real output with one or more of `exit_code` (default 0), `last_line` (a
regex), `output_empty: true`, `contains` (a regex anywhere in the output).

```yaml
- id: full-run
  title: Full run
  kind: long_command
  command: scripts/runner all --full
  status: scripts/runner status
  done: '^STATUS run=\S+ mode=full 11/11 ok; next: done$'
  fail: '^STATUS run=\S+ STALE'      # plus any per-stage line matching '^\S+ +FAIL'
  expect: {last_line: '^OK run=\S+ mode=full stages=11/11$'}
  timeout: 3h
  on_fail: escalate
```

### R2. Where the model is used, and how
The model is called only for **triage** after a failed step (retry, a known fix, or escalate,
from the capped output), for **`edit_from_words`** (a fix described in words with an anchor),
for an **optional summary** in `report`, and, when a profile is mapped to it, as the
**`planner`** (R24), whose drafts the user approves before anything applies them. Each call is a fresh `/api/chat` conversation with
native tool calling, holding a short role prompt, the step (id, title, instruction), the previous
step's result line and the capped output (R5). No whole run sheet, no history. A call ends when
the model calls `finish_step` (R7). Order and skipping are decided by the harness, never by the
model.

### R3. Results are checked by the harness
A step's result is its `expect` check against the real output and exit code. The model's claims
never count. `STALE`, `RUNNING`, `INCOMPLETE` and `next: <stage>` are never treated as done. A
failed check is handled by `on_fail`.

### R4. Long jobs wait on events
A `long_command` starts detached (own session, stdin from `/dev/null`, output to the run folder),
survives the harness and is never killed with it. The harness stores the PID and waits for the
process to exit; as a fallback it runs `status` every N minutes (default 5). **Done** is the
`done` pattern on the status's last line, **failed** the `fail` pattern or a timeout. The model
is not called while waiting. After a restart the harness re-attaches by PID and status (R12).

### R5. Tools: few, restricted, short output
The model gets at most `read_excerpt(file, start, lines)` (files the step names, ≤ 200 lines),
`edit(file, old, new)` (old text exactly once; `edit_from_words` only) and `finish_step` (R7).
No shell. The harness runs every command itself, from the config's allowlist, in a fixed working
directory: no network, no `git push`, no deleting outside named scratch folders. Output reaches
the model as at most the last 40 lines and 4 KB, with a marker when cut; the full output goes to
the run folder (R10).

### R6. Continue an early stop
If a model call ends without `finish_step`, the harness nudges in the same conversation ("Call
finish_step for step <id> now: …"). After 2 nudges per call it escalates (R8). Every nudge is
logged.

### R7. Structured answers
`finish_step` arguments, validated against a JSON schema: `step_id`, `decision` (`done`,
`retry`, `fix`, `escalate`), `result_line`, `notes` (≤ 300 characters). An invalid call counts
as a nudge. A triage `done` is ignored: only R3 decides success, so it counts as `escalate`.
Reports for people are generated from the log, not by the model.

### R8. Escalation and the judge
- **When:** `on_fail: escalate`, a triage `escalate`, any limit reached, or an unexpected state.
- **What:** an incident file (step, command, the last 40 lines, the model's notes); then, per
  config, a `judge` step runs or the harness stops and waits for the user.
- **The `judge` kind:** runs the project's packet command, which must succeed, and checks the
  packet's summary file for the required PASS lines (a packet command may print `OK` even when a
  check inside failed, so `OK` alone is not enough); calls the configured judge command with the
  packet path, or hands it to a coordinator; reads back `verdict.md` (APPROVED or CHANGES
  REQUIRED) and `fixes.json`.
- **Limits** (each reached limit escalates to the user): retries per step (from the step),
  nudges per model call (2), triage calls per step (1), judge rounds (3).

### R9. Fix lists
`fixes.json` holds R1 steps, `edit` (exact) and `edit_from_words`. The harness applies the
`edit` steps itself and calls the model only for `edit_from_words`; then it commits (a fixed
message, only the named files) and starts the follow-up run sheet. A runner whose status says
`STALE` after the commit gives the cue for a new run.

### R10. Files on disk and observability
Everything for a run lives in `<workspace>/harness/runs/<run-id>/` (`YYYYMMDD-HHMMSS`):
`state.json` (current step, counters, job PIDs), `events.jsonl` (one event per action: step
start and end, command, exit code, last line, tokens in and out, time, nudges, escalations),
`outputs/` (full command output), `model/` (each model conversation, kept as future training
data), `incidents/` and `report.md`.

### R11. Measurements
`report.md` lists steps, nudges, triage calls and escalations per failure type; tokens per step
and in total; wall time split into model time and job time; whether it finished unattended. The
format is the same for every harness and model, so the harness can be compared with a general
agent and models with each other. It ends with a block to paste into research notes.

### R12. Crash-safe and resumable
`state.json` is written after every step. `harness resume <run-id>` continues at that step and
re-attaches to running jobs (R4). Running a finished sheet again is a new run with a new id.

### R13. Configuration
One file, `harness.toml`, next to the run sheet (or `--config`): `[model]` (endpoint, api
`ollama` or `openai`, name, context), `[limits]`, `[judge]` (mode `stop` by default, or `call`
with a command template holding `{packet}`), `[workspace]` (root, cwd). See
[design.md](design.md) §4-§8 for the full set.

### R14. CLI
`harness run <sheet.yaml> [--config F] [--model NAME] [--dry-run]`, `harness status [<run-id>]`
(one screen: current step, wait state, counters), `harness tail [<run-id>]`,
`harness resume <run-id>`, `harness report <run-id>`.

### R15. Safety
Writes only inside the configured workspace (and never into paths the config denies); never
pushes; never installs software.

### R16. MCP in both directions
- **Client:** the harness connects to the MCP servers in `harness.toml` and offers their tools
  to the model, filtered by a per-step allowlist. R5's limits still apply.
- **Server:** `harness mcp` exposes `run`, `status`, `resume`, `report` and `submit_verdict`, so a
  coordinator (e.g. Claude Code) can drive it. In judge mode `stop` the verdict and `fixes.json`
  come back through `submit_verdict`.

### Human use (R17-R20, added 2026-12-19)

People use the harness too, not only coordinators. **The usability bar is Claude Code:** chat
with live tool calls, readable diffs, permission prompts, sessions that survive a restart, and
fast feedback. The same harness rules hold for people as for the model: guarded tools, capped
output, results checked by the harness.

### R17. Interactive chat agent
A person can chat with the local model in a **session**. The model works in turns with tools:
read and search files, edit and write files, run commands, and allowlisted MCP tools. Every
tool goes through the same guards as run sheets (pathguard, the command policy, capped output).
- **Permission prompts:** edits, writes and commands ask first (allow once, allow for this
  session, deny with a note), unless the person picks a looser mode for the session. Commands
  outside the allowlist can be allowed per session by the person, never by the model; the
  built-in denies (design §7) stay hard.
- **Small-model help:** the harness keeps the conversation inside the model's context (it
  compacts old turns into a summary before the limit), caps tool output (R5), nudges when the
  model stops mid-task (R6), and checks claims it can (an edit's diff is shown from the real
  file, a command's result from its real exit code).
- **Sessions** are saved like runs (folder, events, the full conversation) and can be resumed,
  listed and exported as training data.
- A session can start a run sheet, and a run's escalation can open a session with the incident
  loaded.
- **Claude Code basics in v1:** interrupt at any time (Esc or Stop: the answer stops, a running
  command is killed, a pending permission counts as denied, the partial answer stays); streamed
  answers; a live card per tool call showing what was read, searched, edited or run; a context
  meter ("62 % of 32k") and a notice when the conversation was compacted; slash commands (at
  least `/clear`, `/compact`, `/mode`, `/model`, `/stop`, `/resume`); `@file` to attach a file;
  Enter sends, Esc stops; the permission mode can change during a session; several sessions side
  by side.
- **Later:** undo of an edit (the pre-edit content is kept, a diff card offers "revert"),
  history search, image attachments.

### R18. `harness serve`: one API for all front ends
A local server (bound to `127.0.0.1` by default, with a token) exposes runs and sessions:
start, status, resume, stop, answer an escalation, submit a verdict; create, resume and talk to
a session, answer a permission prompt. Live updates stream as server-sent events from the same
events the CLI writes. The web UI and the VS Code extension use only this API.

### R19. Web UI
Served by `harness serve`, embedded in the binary (no separate install). It shows:
- **Runs:** list, live step progress, job wait state, the output tail, model calls with their
  nudges, incidents with the actions they allow (retry, resume, submit a verdict), the report.
- **Chat:** sessions with streaming answers, tool calls as they happen, diffs, permission
  prompts, stop and resume.
Usable on a laptop screen and a phone; light and dark mode.

### R20. VS Code extension
An extension for VS Code and VSCodium with its own panel, using the R18 API:
- chat in a side panel, with permission prompts inline;
- proposed edits as **native diff editors**, accepted or rejected there; file and line
  references open in the editor;
- a runs view (tree) with live state, commands to start, resume and stop a run, and the output
  tail;
- it starts `harness serve` for the workspace if none is running.

### R21. Model roles: local by default, external where it matters
Each kind of model work is a **role** with its own model, so critical work can move to a
stronger external model while the routine work stays local:

| Role | Default | Typical external choice |
|---|---|---|
| `executor` (`edit_from_words`) | local | — |
| `triage` | local | external as a second opinion before escalating |
| `chat` (R17) | local | external for a hard session |
| `compaction` (R17) | local | Claude (a small, fast model): a bad summary derails everything after it |
| `summary` (report) | local | — |
| `judge` (R8) | the judge command | Claude or another cloud model through the API; a large local profile (R24) |
| `planner` (R24) | off | a large local profile or Claude: drafts fix lists and sheet changes for the user to approve |

- A role names a **model profile**: the local Ollama model, Claude through the Anthropic API,
  or any OpenAI-compatible endpoint.
- **Fallback chains:** a role can list profiles in order; the next one is tried when the
  previous one fails (no `finish_step` after the nudges, invalid answers, the server is down),
  before the harness escalates to a person.
- **Visible and bounded:** every external call is an event (role, model, tokens, cost estimate,
  why it was used); per-run and per-session limits on external calls and tokens; a run or a
  session can be forced local only, and then every role, compaction included, uses the first
  local profile of its chain (the local model if the chain has none). API keys come from the
  environment, never from `harness.toml` or the logs.
- People can switch a chat session's model at any time (R17, `/model`).

### R22. Specialised models with LoRA (added 2026-12-19)
Small models on consumer hardware get better at a narrow job when they are fine-tuned on it.
The harness already records every model call with its checked outcome (R10), so it closes the
loop: **data → adapter → evaluation → profile**.
- **Dataset export:** from run and session folders, per role, only calls whose **label** the
  outcome proved. v1 roles: `triage`, `edit_from_words`, `chat` (`compaction` and `summary`
  have no reliable outcome signal yet and are left out). Triage labels come from what happened
  next: a `retry` or `fix` whose next attempt passed, an escalation a person confirmed, and a
  `retry` that failed and was then escalated is labelled `escalate`. The manifest reports the
  count per decision, and training needs a minimum per class, so the model also learns when to
  stop. Secrets are scrubbed; near-identical prompts (retries repeat them) are deduplicated
  across the split; the split into train and held-out sets is by run or session, never by row.
- **Teacher answers are opt-in:** answers from an external fallback model (R21) can serve as
  examples for the local model only with `[lora] allow_teacher = true` (default `false`); check
  the provider's terms on training with its outputs first. Teacher rows never go into the
  held-out set.
- **Training is external:** the harness never installs a trainer. A configured command (for
  example a trainer in a ROCm container) gets the dataset and writes an adapter. The harness
  starts it like a `long_command` (detached, resumable, logged).
- **Evaluation gate:** a held-out replay suite runs the base model and base + adapter with the
  serving template, at temperature 0 with a fixed seed and N repeats (GPU inference is not fully
  deterministic), and scores what the harness can check: decision accuracy, valid
  `finish_step`, nudges needed, `verify` pass rate, plus a regression set of unrelated calls.
  It is a single-call replay of the recorded context, not a new multi-step run. Promotion needs
  a minimum held-out size and a **paired** comparison whose lower confidence bound of the gain
  is above the configured margin, with no regression beyond its limit. The base score is
  re-measured whenever the base model's digest changes.
- **Deploy and use:** a configured command makes the adapter servable (for example a GGUF LoRA
  in Ollama via `ADAPTER`, or `llama-server --lora`); a promoted adapter becomes a model profile
  (`lora:<name>`), so a role can use it (`triage = ["lora:triage-v1", "local", "claude-strong"]`).
- **Trusted commands:** the train and deploy commands come only from `harness.toml` (the
  owner's file), never from run sheets or a model. They run without a shell, as argv templates
  whose placeholders are substituted as single arguments, and are logged like any command.
- **Registry:** every adapter has a manifest (base model and its digest, dataset hash and size,
  trainer command and version, chat template, metrics against the base, status `trained`,
  `promoted` or `rejected`), so a result can be traced and reproduced.

### R23. Sandboxed commands (added 2026-12-20, revised the same day: container images first)
Every command and job the harness starts runs in a container of a rootless container runtime
(podman), from an **image the project chooses**, never on the host root (marco, 2026-12-20).
- **The image is the toolbox:** the harness ships a small base image definition; a project
  names its own image in `harness.toml` (or a Containerfile the harness builds), usually
  `FROM` the base with its tools added. A step may name another image (a special toolchain).
  Images are pinned by digest; the digest goes into the run's state and report.
- **Filesystem:** the workspace is the only writable tree (bound read-write at the same path
  as on the host); the image's root is read-only; `/tmp` is a private folder under the user's
  cache; the workspace's `harness/` folder is read-only and the run folder is not mounted, so
  a command can't touch the run's own files; host paths a project needs (a toolchain, a data
  set) are bound in **read-only**, only when listed; devices (for example GPU devices) only
  when listed. No container runtime socket and none of the user's runtime sockets are mounted.
- **A container per attempt:** every attempt of every step runs in a container of its own
  (starting one costs about as much as an exec into a running one); when the command ends,
  everything it started ends with the container. A long job's container outlives the harness
  and is re-attached on resume. Protected files (git metadata, the config, the sheets, the fix
  lists, the image's Containerfile) are read-only inside, and the harness's run files are not
  visible at all.
- **Processes and privileges:** no capabilities, `no-new-privileges`, an init as PID 1 that
  reaps and forwards signals; the user's uid inside (`keep-id`), so files in the workspace
  keep their owner.
- **Resources:** memory, CPU, process and disk limits from the config or the step, checked to
  be in effect; stopping a job stops its container, which kills every process in it (also
  ones that called `setsid`).
- **Network:** none by default; a step may ask for user-mode networking (no host loopback) or
  the host network (a waiver, reported).
- **One active run per workspace** when the sandbox is on, so no other run writes while a
  job runs; the identity of protected files is checked at every start.
- **Only its own containers:** the harness stops or removes only containers whose full id it
  recorded in this workspace's state; labels and names only narrow a listing, since an image
  can carry any label. Other containers on the machine (a model server, say) are never
  touched.
- **Fail closed:** without a working runtime or image the command does not run (a clear error
  that names what is missing), unless `[sandbox] mode = "off"` (or a step's `sandbox: off`)
  says so explicitly, which every run then reports. `harness sandbox check` shows what works.
- **Native fallback (later):** the same guarantees from kernel features directly (namespaces,
  cgroups through the user's service manager) for machines without a container runtime;
  designed (design §14), built only when needed.

### R24. Model size sets the limits (added 2026-12-20)
The harness serves local models of any size, so what a model may do comes from its **model
profile** (R21), not from constants tuned for one size:
- **Limits per profile:** prompt budget, output lines and bytes shown, tool calls per answer
  and per call, tool rounds, nudges and the call timeout. A profile that sets nothing keeps
  today's values (8 KB prompt, 40 lines / 4 KB, 8 / 24 tool calls, 12 rounds, 2 nudges, 5 min),
  which `[limits]` (R13) keeps setting for every profile; a profile or its preset overrides
  them. Run-wide counts (triage calls, judge rounds, fix list size) stay in `[limits]` only.
  `prompt_bytes = "auto"` takes a share of the profile's context size instead of the 8 KB; the
  `medium` and `large` presets use it.
- **The user adjusts the profiles** (marco, 2026-12-20): every limit of a profile is a key in
  `harness.toml`; built-in presets (`small`, `medium`, `large`) are only starting
  points a profile can name and override key by key. A run can pick another profile for a role
  (`--profile <role>=<profile>`), a step can name one, and a chat session can switch with
  `/model` (R17). Limits are validated (a budget larger than the model's context is refused)
  and the limits in effect are recorded with every call, so a report shows which settings a
  result came from.
- **Roles:** `[roles]` (R21) stays the one place that maps a role to a profile; profiles carry
  no role list. Mapped to a large local profile, the `judge` or the new `planner` (drafts fix
  lists and run sheet changes for the user to approve) keeps a run local end to end. A local model as the coordinator of other runs
  (through `harness mcp`, R16) is a supported setup, not the default; it is only expected to
  work with large models.
- **Router for small profiles:** a step that offers more tools than its profile's
  `max_tools` allows is split into two calls: one that only picks a tool group (no tools, one
  enum answer), then one with only that group's tools. Off for profiles that set no limit.
- **The engine still owns the process** at every size (R2): ordering, waiting, checks, edits
  and limits stay deterministic, because that is cheaper, repeatable and resumable, not only
  because small models are weak.

## 5. Non-functional

- **Language and size:** Go; one small, readable binary `harness` that runs on the host and
  installs nothing.
- **Tests:** unit tests for the step engine, `expect`, output capping, nudges, limits and the
  exact edit; replay tests with a fake model that plays back recorded answers. Live checks,
  when a task calls for them, use the default model (gpt-oss:20b); a 7B model only for quick
  smoke tests.
- **Generic:** projects keep their own run sheets and configs; nothing project-specific lives in
  this repo.

## 6. Acceptance tests

1. **Stale status:** the status says `11/11 ok; next: done` from an old run. The harness starts a
   new run and only accepts `done` for the new run id.
2. **Code changed:** after a fix commit the status says `STALE`. The harness starts a new run.
3. **Failed check in the packet:** the packet prints `OK … missing=[]`, but its summary says
   `make check: FAIL`. That is an escalation, never success.
4. **Early stop:** the fake model answers with text only ("continue in the next reply"). The
   harness nudges twice, then escalates.
5. **Long job:** a fake slow job (`sleep 20`, then a done status line) runs with no model calls
   during the wait, and survives killing and resuming the harness.
6. **Long output:** a 400-line output reaches the model as at most 40 lines.
7. **Fix list:** four exact edits as `fixes.json` are applied by the harness, the verify commands
   pass, and one commit holds the four files.
8. **End to end:** a real project's run sheet with the real gpt-oss:20b finishes unattended and
   its packet step succeeds. Run by the project that uses the harness, not from this repo.

### Human use (R17-R21)

9. **Restart with a pending permission:** a session waits on an edit permission; the server
   restarts; the request is offered again (re-rendered if the file changed) and nothing was
   applied meanwhile.
10. **Interrupt:** Stop during a running command kills its process group; the partial answer
    stays; a pending permission is recorded as denied.
11. **Localhost safety:** requests with a foreign `Host` or `Origin`, without a session cookie
    or token, or with a used login code are refused.
12. **Live events:** an SSE client that reconnects with `Last-Event-ID` gets exactly the missed
    events, none twice.
13. **Compaction:** a session that grows past the threshold stays within the model's context,
    keeps the full history on disk and shows a compaction notice.
14. **Fallback:** a role whose local model fails twice moves to the next profile, records a
    `model_fallback` event, and a `done` from any model still counts as escalate.
15. **Dataset export:** from recorded runs with known outcomes, only verified calls are exported,
    secrets are scrubbed, and no run appears in both the train and the held-out set.
16. **Evaluation gate:** with a fake trainer and a replay model, an adapter that scores below the
    base is rejected and one that beats it by the margin is promoted and registered as a
    profile.
17. **Sandbox:** in a test image, a command that tries to write outside the workspace (also
    under `$HOME`), to `.git` (a hook), `harness.toml` or a sheet, to a read-only host mount,
    to read the run's `state.json`, to open a network connection, to reach the user's session
    bus or the container runtime's socket, or to leave a `setsid` background process behind
    fails in each case (the process is gone before the next step starts); the workspace write
    lands with the user as owner; `/tmp` is private; a job over its memory limit is reported
    as `resource_limit`; a detached job keeps running across a harness restart and is killed
    completely when its step times out; a crash between creating and starting a container
    neither loses the attempt nor runs it twice; a container whose id is not in the state,
    even one with the harness's labels, is never stopped or removed; a log over its budget
    fails the step's check; a moved image tag doesn't change the image a resumed run uses; a
    socket file in the workspace stops the run; a command that renames the folder of a
    protected file and puts another one in its place, or creates a file matching `[mcp]
    sheets`, stops the run; a command over its pids or CPU limit is held to it (fork fails,
    CPU throttled), and a limit the runtime did not apply stops the step; a command that fills
    the disk past `disk_min_free` is stopped; a crash at each launch phase (before create,
    after create, after saving the id, after start) resumes without losing or repeating the
    attempt; a missing runtime or image stops the step with `sandbox_unavailable`, and
    `mode = "off"` runs it and is reported.

### Model profiles (R24)

18. **Limits per profile:** the same failed step, triaged with a replay model under two
    profiles (a small one with an 8 KB budget and `max_tools = 3`, a large one with a 32 KB
    budget and no tool limit), gets a prompt within each profile's budget; the small profile's
    call goes through the router (a group pick, then only that group's tools), the large one's
    does not; a profile that overrides one preset key keeps the preset's other values, and the
    record of each call names the limits it ran with.

## 7. Out of scope

Authoring project code (the cloud author), judging visual results (the judge), installing or
writing a model trainer (R22 calls an external one).
An interactive agent and a UI are in scope since R17-R21 (they were not in the first version
of these requirements).
