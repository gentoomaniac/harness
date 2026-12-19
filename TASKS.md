# Tasks

One task at a time: worker, review, merge. **We build the tooling; projects run it** (marco, 2026-12-19): we never start a project's real jobs ourselves, we ask its session for test runs. Delivery is the binary in `~/bin/harness`. Requirements R1-R16 and acceptance tests (AT 1-8) are
from [docs/requirements.md](docs/requirements.md); the inside is in [docs/design.md](docs/design.md).

| # | Task | Covers | State |
|---|---|---|---|
| 0 | Scaffold from go-template, docs, task list | - | done |
| 1a | Core data: `capout`, `expect`, `runsheet` (+ vars, validation), `config` | R1, R13 | done |
| 1b | `execx`: argv parsing, allowlist and built-in denies, `harness _job` wrapper, detached start, PID + start-time checks, exit file | R4, R5, R15 | done |
| 2a | Engine without model: `rundir` (state, events, lock), kinds `command`, `long_command` (fresh rule), `edit`, `commit`; `on_fail`, retries, escalation, resume | R3, R4, R10, R12; AT 1, 2, 5 | open |
| 2b | CLI: `run`, `status`, `tail`, `resume`, `--dry-run`, `--var`, `--model` | R14 | open |
| 3 | Model: `model` (Ollama, OpenAI, replay), `tools`, `agent` (nudges, `finish_step`); triage and `edit_from_words` in the engine | R2, R5-R7; AT 4, 6 | open |
| 4 | Judge and fixes: `judge` kind, file checks, `apply_fixes`, limits, judge `stop`/`call` | R8, R9; AT 3, 7 | open |
| 5 | MCP client and `harness mcp` server | R16 | open |
| 6 | `report.md` metrics; user docs `docs/runsheet.md` and `docs/config.md`; generic examples in `examples/` (a fake project modelled on the failures F1-F6, used by our own tests); a live smoke test with a fake job | R11; AT 8 prep | open |
| 7 | AT 8: a real project's run end to end. The project writes and runs its own sheet and config with `~/bin/harness`; it's a test, run only after asking marco; we read the run folder and fix findings | AT 8 | waits for task 6 |
| 8 | Chat sessions (`pkg/session`): turn loop, chat tools, permission requests and modes, context compaction, session folder, resume, `harness chat` for the terminal | R17 | open |
| 9 | `harness serve` (`pkg/server`): REST, SSE event streams, token auth, detached runs | R18 | open |
| 10 | Web UI (`web/`, Preact + Vite, embedded): runs, run detail, chat with diffs and prompts | R19 | open |
| 11 | VS Code extension (`vscode/`): chat panel, native diff editors for edits, runs tree view, `.vsix` | R20 | open |
