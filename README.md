# local-harness

A harness that gets the most out of a **small local LLM** (gpt-oss:20b on Ollama today) as the
executor of scripted work. The harness owns the process: it runs commands, waits for long jobs,
checks every result against the real output, applies exact edits, counts limits and escalates.
The model is called only for small judgement calls, each in a fresh conversation that must end
with a structured answer. A cloud model or a person judges; the user approves.

Generic by design: a project brings a run sheet (YAML), a `harness.toml` and, from its judge,
fix lists. Projects keep their run sheets and configs in their own repos.

Status: under construction, see [TASKS.md](TASKS.md).

## Docs

| File | What |
|---|---|
| [docs/architecture.md](docs/architecture.md) | the inner workings in diagrams: layers, step flow, long jobs, model calls, safety, MCP |
| [docs/design.md](docs/design.md) | the exact rules, package by package |
| [docs/learning-log.md](docs/learning-log.md) | decisions, experiments and lessons (research notes) |
| [AGENTS.md](AGENTS.md) | rules for agents working on this repo |
| [TASKS.md](TASKS.md) | task queue and what's done |
| [docs/requirements.md](docs/requirements.md) | the requirements (R1-R16) and acceptance tests |

## Build and check

```bash
make build    # ./harness, version stamped from git
make install  # copies it to ~/bin/harness
make check    # gofumpt, go vet, race tests; prints OK
./harness -V
```

Needs Go 1.25+ and `gofumpt`. The installed `staticcheck` is too old for Go 1.27
(`export data version 5`); update it with `go install honnef.co/go/tools/cmd/staticcheck@latest`
and it goes back into `make check`.

## Usage (planned, R14)

```bash
harness run <sheet.yaml> [--config harness.toml] [--model NAME] [--var k=v] [--dry-run]
harness status [<run-id>]
harness tail [<run-id>]
harness resume <run-id>
harness report <run-id>
harness mcp                 # MCP server over stdio for coordinators (Claude Code)
```
