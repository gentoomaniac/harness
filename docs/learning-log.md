# Learning log

Decisions, experiments and lessons while building the harness, newest first. Each entry: date,
what, why, and (for experiments) what we saw. Claims are *checked* (seen, with how) or
*expected* (not yet seen).

## 2026-12-19: who runs what

- **We build, DK2 runs.** marco: this project writes the tooling; the DK2 session runs it on
  its jobs (and can run test jobs when we ask). So delivery is an installed binary
  (`make install` → `~/bin/harness`) plus run sheets and docs, and real-model tests are
  requests to DK2, not runs from here. A side effect *(expected)*: only one session puts load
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
- **Allowlist by argv patterns, not prefixes.** A prefix like `scripts/creature` allows any
  arguments. Entries now match token by token (`re:` regexes, a final `*`), and some commands
  are always denied (`git push`, `rm`, network tools). Committing is a step kind, not a command
  the model or sheet can shape.
- **Honest limit.** An allowed script can still write anywhere; the harness's safety rules bind
  the harness and the model, not the project's own scripts.
- **Every limit has a unit.** Nudges per model call, triage per step, judge rounds per run
  chain: written as one table, because "after 2 nudges" alone was ambiguous.

## 2026-12-19: start

- **Why a harness at all.** The DK2 proof of concept (`docs/hybrid-poc.md` there) ran
  gpt-oss:20b under opencode. It executed commands and exact edits well, but failed on process:
  it trusted a stale `11/11 ok` (F1, F2), reported success over a failed check (F3), ended a
  one-shot session mid-answer on a 400-line log (F4), polled with `sleep` (F5) and searched the
  wrong folder (F6). All six are fixed by moving process control out of the model. *checked in
  the DK2 runs.*
- **Go, not Python.** The spec draft said Python + PyYAML; marco chose Go from his
  `go-template`: one static binary, no runtime to install, and good process control
  (`setsid`, PIDs, signals) in the standard library.
- **Its own repo, generic.** marco: reusable for other tasks, so the DK2 specifics are data
  (run sheet, config) and the code knows nothing about creatures.
- **MCP both ways.** Client: the model can get tools from MCP servers, but only those a step
  allows. Server: Claude Code can start and steer runs and hand in verdicts.
- **Judge mode `stop` by default.** The cloud judge (GPT Sol) has usage limits, and a person
  or coordinator stays in the loop for now.
- **Tooling note.** The installed `staticcheck` can't read Go 1.27 export data, so `make check`
  runs gofumpt, vet and race tests only until it's updated.
