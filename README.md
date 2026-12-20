# local-harness

A harness that gets the most out of a **local LLM** as the executor of scripted work: from a
7B model to the largest one the machine can run (gpt-oss:20b on Ollama today). The harness
owns the process: it runs commands, waits for long jobs, checks every result against the real
output, applies exact edits, counts limits and escalates. The model is called only for small
judgement calls, each in a fresh conversation that must end with a structured answer. A cloud
model or a person judges; the user approves.

Generic by design: a project brings a run sheet (YAML), a `harness.toml` and, from its judge,
fix lists. Projects keep their run sheets and configs in their own repos.

Status: under construction, see [TASKS.md](TASKS.md).

## Docs

| File | What |
|---|---|
| [docs/usage.md](docs/usage.md) | **start here:** quickstart, every command with its flags and exit codes, the run folder |
| [docs/runsheet.md](docs/runsheet.md) | every run sheet field and step kind |
| [docs/config.md](docs/config.md) | every `harness.toml` key |
| [examples/hello](examples/hello) | a small example that runs as is |
| [examples/flaky-project](examples/flaky-project) | a fake project that fails the way real ones did (F1-F6), one sheet per scenario |
| [docs/architecture.md](docs/architecture.md) | the inner workings in diagrams: layers, step flow, long jobs, model calls, safety, MCP |
| [docs/design.md](docs/design.md) | the exact rules, package by package |
| [docs/learning-log.md](docs/learning-log.md) | decisions, experiments and lessons (research notes) |
| [AGENTS.md](AGENTS.md) | rules for agents working on this repo |
| [TASKS.md](TASKS.md) | task queue and what's done |
| [docs/requirements.md](docs/requirements.md) | the requirements (R1-R24) and acceptance tests |

## Build and check

```bash
make build    # ./harness, version stamped from git
make install  # copies it to ~/bin/harness
make check    # gofumpt, go vet, race tests; prints OK
make smoke    # live test against the local Ollama (not part of check)
./harness -V
```

Needs Go 1.25+ and `gofumpt`. The installed `staticcheck` is too old for Go 1.27
(`export data version 5`); update it with `go install honnef.co/go/tools/cmd/staticcheck@latest`
and it goes back into `make check`.

## Usage (R14)

```bash
harness run <sheet.yaml> [--config harness.toml] [--var k=v] [--model NAME] [--dry-run] [--detach]
harness status [<run-id>] [--json]
harness tail [<run-id>] [-f]
harness resume <run-id>
harness runs
```

Sheets with `command`, `long_command`, `edit`, `edit_from_words`, `commit`, `judge` and `apply_fixes` steps run today,
with a local model (Ollama or an OpenAI-compatible server) for triage and `edit_from_words`; so
do `judge` (stop or call mode) and `apply_fixes` steps. `harness mcp` serves
them to an MCP client, and a step's `model_tools` offer MCP tools to its model; `harness report`
writes the run report. See [docs/usage.md](docs/usage.md).
