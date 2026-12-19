# Rules for agents on this repo

Global rules (`~/.claude/CLAUDE.md`, `~/git/claude/docs/`) apply; these are the project's own.

- **Generic core.** No project-specific names, commands or paths in Go code. Project behaviour
  is data: run sheets, `harness.toml`, `fixes.json`. Projects write their own run sheets and
  configs and keep them in their own repos; this repo ships the user docs (`docs/usage.md`, `docs/runsheet.md`,
  `docs/config.md`) and generic examples in `examples/`.
- **Document everything.** This is also a learning and research project. Every change updates
  `docs/design.md` (how), the diagrams in `docs/architecture.md` when a flow or a
  dependency changes, and, for decisions, experiments or surprises, `docs/learning-log.md`
  (why and what we learned), in the same commit. Exported Go identifiers get doc comments.
- **Checks:** `make check` must print `OK`. Tests use temp dirs (`t.TempDir()`), fake commands
  and the replay model; never the real Ollama or a real project's workspace.
- **Scratch and test runs** outside `go test` go under `~/.cache/local-harness-work/<task>/`,
  not `/tmp` (tmpfs).
- **We build, projects run it.** Never run a project's real jobs from here; ask that project's
  session for test runs. Delivery: `make install` puts the binary in `~/bin/harness`.
- **Never:** install software (give marco the steps), push (except the coordinator, below),
  restart or reconfigure the local model container (shared GPU).
- **Machine-local rules** (paths of the projects that use the harness, what not to touch there)
  are in the git-ignored `AGENTS.local.md` when it exists. Read it too.
- **No project names in this repo.** It is public and generic: no names, paths or details of
  the projects that use it, in code, tests, docs or commit messages.
- **Live model tests** (real Ollama at `127.0.0.1:11434`) only when the task says so, short and
  one at a time.
- **Commits:** atomic, imperative subject, body says why. Work on branches; the coordinator
  merges to `main` (fast-forward) after review.
- **Push (marco, 2026-12-19):** after every merge the coordinator pushes `main` to both
  remotes: `origin` (Forgejo, git.srv.gentoomaniac.net) is the main repository; `github` is
  a mirror that runs the workflows (tests on every push, goreleaser builds on `v*` tags).
  Pushes go with the write deploy key in the
  git-ignored `.deploy/` (set as `core.sshCommand` in the local git config). Never
  force-push. Workers and reviewers never push.
- **Workers and reviewers** never start helper agents of their own.
