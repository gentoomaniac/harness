# Tasks

One task at a time: worker, review, merge. Requirements R1-R16 and acceptance tests (AT 1-8) are
from the DK2 spec; the inside is in [docs/design.md](docs/design.md).

| # | Task | Covers | State |
|---|---|---|---|
| 0 | Scaffold from go-template, docs, task list | - | in review |
| 1a | Core data: `capout`, `expect`, `runsheet` (+ vars, validation), `config` | R1, R13 | open |
| 1b | `execx`: argv parsing, allowlist and built-in denies, `harness _job` wrapper, detached start, PID + start-time checks, exit file | R4, R5, R15 | open |
| 2a | Engine without model: `rundir` (state, events, lock), kinds `command`, `long_command` (fresh rule), `edit`, `commit`; `on_fail`, retries, escalation, resume | R3, R4, R10, R12; AT 1, 2, 5 | open |
| 2b | CLI: `run`, `status`, `tail`, `resume`, `--dry-run`, `--var`, `--model` | R14 | open |
| 3 | Model: `model` (Ollama, OpenAI, replay), `tools`, `agent` (nudges, `finish_step`); triage and `edit_from_words` in the engine | R2, R5-R7; AT 4, 6 | open |
| 4 | Judge and fixes: `judge` kind, file checks, `apply_fixes`, limits, judge `stop`/`call` | R8, R9; AT 3, 7 | open |
| 5 | MCP client and `harness mcp` server | R16 | open |
| 6 | `report.md` metrics, DK2 example sheets from `RUNSHEET.md` and `FIX-1.md`, a short live smoke test with gpt-oss:20b on a fake job | R11; AT 8 prep | open |
| 7 | AT 8: Imp run end to end (needs marco's OK and DK2's timing) | AT 8 | blocked (ask marco) |
