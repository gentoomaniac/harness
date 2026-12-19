# Tasks

One task at a time: worker, review, merge. Requirements R1-R16 and acceptance tests (AT 1-8) are
from the DK2 spec; the inside is in [docs/design.md](docs/design.md).

| # | Task | Covers | State |
|---|---|---|---|
| 0 | Scaffold from go-template, docs, task list | - | in review |
| 1 | Core data: `config`, `runsheet` (+ vars), `expect`, `capout`, `execx` (allowlist, detached start, PID checks) | R1, R5, R13, R15 | open |
| 2 | Engine without model: `rundir`, kinds `command`, `long_command`, `edit`, `commit`; `on_fail`, retries, escalation, resume; CLI `run`, `status`, `tail`, `resume`, `--dry-run` | R3, R4, R10, R12, R14; AT 1, 2, 5 | open |
| 3 | Model: `model` (Ollama, OpenAI, replay), `tools`, `agent` (nudges, `finish_step`); triage and `edit_from_words` in the engine | R2, R5-R7; AT 4, 6 | open |
| 4 | Judge and fixes: `judge` kind, file checks, `apply_fixes`, limits, judge `stop`/`call` | R8, R9; AT 3, 7 | open |
| 5 | MCP client and `harness mcp` server | R16 | open |
| 6 | `report.md` metrics, DK2 example sheets from `RUNSHEET.md` and `FIX-1.md`, a short live smoke test with gpt-oss:20b on a fake job | R11; AT 8 prep | open |
| 7 | AT 8: Imp run end to end (needs marco's OK and DK2's timing) | AT 8 | blocked (ask marco) |
