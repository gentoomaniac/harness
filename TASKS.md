# Tasks

One task at a time: worker, review, merge. **We build the tooling; projects run it** (marco, 2026-12-19): we never start a project's real jobs ourselves, we ask its session for test runs. Delivery is the binary in `~/bin/harness`. Requirements R1-R24 and acceptance tests (AT 1-18) are
from [docs/requirements.md](docs/requirements.md); the inside is in [docs/design.md](docs/design.md).

| # | Task | Covers | State |
|---|---|---|---|
| 0 | Scaffold from go-template, docs, task list | - | done |
| 1a | Core data: `capout`, `expect`, `runsheet` (+ vars, validation), `config` | R1, R13 | done |
| 1b | `execx`: argv parsing, allowlist and built-in denies, `harness _job` wrapper, detached start, PID + start-time checks, exit file | R4, R5, R15 | done |
| 2a | Engine without model: `rundir` (state, events, lock), kinds `command`, `long_command` (fresh rule), `edit`, `commit`; `on_fail`, retries, escalation, resume | R3, R4, R10, R12; AT 1, 2, 5 | done |
| 2b | CLI: `run`, `status`, `tail`, `resume`, `--dry-run`, `--var`, `--model`, `--detach`, `runs`; user docs `usage.md`, `runsheet.md`, `config.md`; `examples/hello` | R14 | done |
| 3a | Model calls: `model` (Ollama, OpenAI-compatible, replay fake), `tools`, `agent` (tool loop, nudges, `finish_step`; each `model/*.json` stores the rendered request and template id, for R22); triage and `edit_from_words` in the engine | R2, R5-R7; AT 4, 6 | done |
| 3b | Model roles: `anthropic` client (Messages API, tools, streaming, caching), role router with fallback chains, `[models]`/`[roles]`/`[external]` config, external-call events and limits, `local_only`, judge as a profile; limits per profile with presets the user overrides, `--profile`, the tool router for small profiles, the `planner` role (drafts a `fixes.json` the user accepts) | R21, R24; AT 14, 18 | open |
| 4 | Judge and fixes: `judge` kind, file checks, `apply_fixes`, limits, judge `stop`/`call` | R8, R9; AT 3, 7 | done |
| 4b | Sandbox: `pkg/sandbox` (`_sandbox` shim as PID 1: user/mount/PID/net/IPC/UTS namespaces, uid 0 inside then a nested namespace back to the user, recursive read-only host via `mount_setattr`, workspace bind or overlay, `harness/` read-only, fresh `/dev`, private tmp, devices, hidden deny paths and `/run/user`, `lo` up), `_job` → `_sandbox` → command, per-attempt transient systemd user scopes with `Delegate=yes` and `CLONE_INTO_CGROUP` (limits, `cgroup.kill`, re-attach on resume, `resource_limit`), `harness sandbox check`, fail closed with `mode = "off"`/`sandbox: off`, `[sandbox]` config; tests skip where user namespaces are blocked | R23; AT 17 | open |
| 5 | MCP client and `harness mcp` server | R16 | done |
| 6 | `report.md` metrics; generic examples in `examples/` beyond `hello` (a fake project modelled on the failures F1-F6, used by our own tests); a live smoke test with a fake job | R11; AT 8 prep | open |
| 7 | AT 8: a real project's run end to end. The project writes and runs its own sheet and config with `~/bin/harness`; it's a test, run only after asking marco; we read the run folder and fix findings | AT 8 | waits for task 6 |
| 8a | Chat sessions (`pkg/session`): turn loop, chat tools, interrupt, context compaction (via the `compaction` role), session folder, `harness chat` for the terminal | R17, R21; AT 10, 13 | open |
| 8b | Chat permissions: requests bound to ids and file hashes, modes, always-ask paths, `allow_session` grants, restart with a pending request, `start_run` and sessions from incidents | R17; AT 9 | open |
| 9 | `harness serve` (`pkg/server`): REST, SSE with `Last-Event-ID`, Host/Origin checks, one-time login code → cookie, detached runs | R18; AT 11, 12 | open |
| 10 | Web UI (`web/`, Preact + Vite, embedded): runs, run detail, chat with diffs and prompts | R19 | open |
| 11 | VS Code extension (`vscode/`): chat panel (webview with `web/chat`, the extension host talks to the API), native diff editors with hash check, runs tree view, `.vsix`; needs task 10 | R20 | open |
| 12 | LoRA loop: `harness lora dataset` (verified calls, scrubbing, split by run), train/deploy commands as a built-in run sheet, `harness lora eval` (replay gate), registry and profile registration; a smoke test with a fake trainer. Needs 3b (roles, profiles) and 8a (session store, for chat data) | R22; AT 15, 16 | open |
| 13 | First real adapter: a `triage` LoRA for `qwen2.5:7b-instruct` once enough verified runs exist. marco sets up the trainer container (we write the steps); the project's session runs the training | R22 | later |
