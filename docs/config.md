# Config reference (`harness.toml`)

The config holds what belongs to a project but not to one run sheet: where the harness may work,
which commands it may start, the limits, the model and the judge. `harness run` looks for it
as `--config`, else `harness.toml` in the current directory, else next to the run sheet, else in
`--workspace` (see [usage.md](usage.md)).

Unknown keys are errors, all problems found are reported together, and every key has a default
except `workspace.root`, which is required (or comes from `--workspace`).

```toml
[workspace]
root = "~/work/my-project"
cwd = "build"
deny = ["secrets"]

[commands]
allow = [
  ["make", "check"],
  ["scripts/runner", "re:^[a-z0-9_]+$", "*"],
  ["git", "log", "*"],
]

[git]
author = "Build Bot <bot@example.com>"
```

## `[workspace]`

Where commands run and what the harness may touch. The harness writes only inside `root`, and
never into `deny`.

| Key | Default | Meaning |
|---|---|---|
| `workspace.root` | required | existing directory; `~` is expanded, a relative path is relative to where you run `harness` (so `"."` is the current directory). Stored absolute with symlinks resolved. Runs are kept in `<root>/harness/runs/` |
| `workspace.cwd` | `.` | working directory of commands, relative to `root` (an absolute path inside `root` is accepted); it must stay inside `root` |
| `workspace.deny` | none | paths that stay forbidden even inside `root`; relative ones are relative to `root` |

## `[commands]`

| Key | Default | Meaning |
|---|---|---|
| `commands.allow` | none | list of argv patterns; a command from a run sheet may start only if one matches |

A pattern is a list of tokens matched against the command's words: a token is a literal or
`re:<regex>`; a final `"*"` allows any further arguments, without it the length must match
exactly. `["make", "check"]` allows exactly `make check`. Some programs are never allowed, whatever
the list says (shells, interpreters, `rm`, network tools, installers, `git` except read-only
subcommands): see [design.md](design.md) section 7.

## `[git]`

| Key | Default | Meaning |
|---|---|---|
| `git.author` | `harness <harness@localhost>` | `"Name <email>"`, author and committer of the `commit` step. The harness runs git without your own git config, so it needs its own identity; a sheet with a `commit` step and no `git.author` gets a warning |

## `[sandbox]`

Where `command` steps run: in a rootless podman container, one per attempt, from an image you
choose (design.md section 14). **The sandbox is not complete yet** (the long-job part, the disk
watch, the socket walk and the identity checks are still to come), so `mode` defaults to `off`
and existing projects run as before. `mode = "on"` fails closed: a step whose image or podman is
missing stops with `sandbox_unavailable` and what to do. `harness sandbox check` shows what the
config would do here.

| Key | Default | Meaning |
|---|---|---|
| `sandbox.mode` | `off` | `on` or `off`. A step's `sandbox: off` turns it off for one step; both are reported in the run's events |
| `sandbox.backend` | `podman` | the only one built |
| `sandbox.image` | `localhost/harness-base:latest` | a local image; a run never pulls or builds. It is resolved to its image id at the start of a run and containers are created from the id. `harness sandbox build` makes the default one from the `images/base/Containerfile` of this repository |
| `sandbox.containerfile` | none | a Containerfile of the project (relative to `workspace.root`) that `harness sandbox build` builds into `localhost/harness-<workspace folder>:latest`; commands then run from that image. Read-only inside the container. Not together with `image` |
| `sandbox.network` | `none` | `none`, `pasta` (user-mode networking: the LAN and the internet, not the host's `127.0.0.1`) or `host` (the host network; a waiver, reported). A step may set its own |
| `sandbox.mounts` | none | absolute host paths bound read-only into every container, at the same path |
| `sandbox.devices` | none | devices (`/dev/dri`) bound into every container; a step may add more. A container with devices also gets the user's supplementary groups |
| `sandbox.memory_max` | `8G` | memory limit of one attempt; a step may set its own. Exceeding it ends the step as `resource_limit` |
| `sandbox.pids_max` | `512` | process limit of one attempt |
| `sandbox.cpus` | `4` | CPU limit of one attempt (a quota: `0.5` is half a CPU) |
| `sandbox.tmp_max` | `1G` | size of the container's own `/tmp` (a tmpfs; its pages count against `memory_max`) |
| `sandbox.log_max` | `64M` | size of one attempt's raw log; the harness stops an attempt that passes it as `resource_limit`, and its output counts as incomplete (its `expect` fails) |
| `sandbox.disk_min_free` | `10G` | for a later part: stop an attempt when the workspace's filesystem gets this full. Read, not acted on yet |
| `sandbox.disk_max` | `20G` | for a later part: the growth of the workspace's filesystem one attempt may cause. Read, not acted on yet |
| `sandbox.git_drivers` | none | for a later part: git filters and drivers you approve (`["lfs"]`). Read, not acted on yet |
| `sandbox.socket_walk_max` | `200000` | for a later part: entries walked for unix sockets at the start of a run. Read, not acted on yet |
| `sandbox.skip_walk` | none | for a later part: folders that walk skips. Read, not acted on yet |

Sizes are a number with an optional `K`, `M`, `G` or `T` (powers of 1024). With `mode = "on"`,
every `mcp.sheets` glob must start with a folder (`sheets/*.yaml`, not `*.yaml`): those folders
are mounted read-only, so a command cannot create a sheet that `harness mcp` would later run.

`image` must be an image reference (it may not start with `-`), `devices` clean paths below
`/dev` without a `:` or `..`, and a `mounts` entry may not lie inside the workspace or contain
it. The whole `[sandbox]` section is part of the config hash, like the rest of the config: a
run started before a change of it cannot be resumed after (the resume says the config
changed).

Inside the container the workspace is writable at the same path; `.git` (and a worktree's git
dir), the config, the sheets, the fix lists, the containerfile and the other protected paths
are read-only; the workspace's `harness/` folder is hidden; `workspace.deny` paths are hidden;
`/tmp` is private. Nothing else of the host is there. The command runs as written, whatever
ENTRYPOINT the image declares, and the host's proxy variables (`http_proxy` and the like, which
may hold credentials) are not passed in: a project that needs a proxy sets it in its image or
its command line. A protected or hidden path that is a symlink, or has one on its way, stops the
run with `sandbox_unavailable`: podman would follow it.

## `[model]`

The chat endpoint for the small judgement calls: triage after a failed step and `edit_from_words`
steps. Nothing connects at the start of a run; a run whose model is not reachable fails at its
first model call, with a message that names the endpoint.

| Key | Default | Meaning |
|---|---|---|
| `model.endpoint` | `http://127.0.0.1:11434` | base URL of the server; for `api = "replay"` the replay file, relative to the config file |
| `model.api` | `ollama` | `ollama` (native `/api/chat`), `openai` (`/v1/chat/completions`) or `replay` (recorded answers from a file, for tests and examples) |
| `model.name` | `gpt-oss:20b` | model name; `--model` replaces it for one run |
| `model.context` | `32768` | context window in tokens, sent as `num_ctx` (Ollama only) |
| `model.temperature` | `0` | sampling temperature |
| `model.max_response_bytes` | `8388608` | the most the harness reads from one answer of the server; a larger answer is an error. Greater than 0 |
| `model.seed` | `0` | sampling seed; with temperature 0 it makes calls as repeatable as the server allows |

**Environment: `HARNESS_OFFLINE=1`** makes the `ollama` and `openai` clients refuse every request
before any network I/O, with the error `model calls are disabled (HARNESS_OFFLINE=1)`. Replay is
unaffected. `make check` sets it, so a test can never reach a real model; `make smoke` does not.

## `[limits]`

Counters that bound what a run may spend; reaching one escalates instead of looping.

| Key | Default | Meaning |
|---|---|---|
| `limits.nudges` | 2 | how often a model that answers without the required structured answer is reminded |
| `limits.triage` | 1 | model triage calls per step after a failure |
| `limits.tool_rounds` | 12 | tool-call rounds in one model call; greater than 0 |
| `limits.judge_rounds` | 3 | judge rounds per run; a `judge` step that would start a further round escalates instead |
| `limits.output_lines` | 40 | lines of command output shown to a model or in an incident; at least 5 |
| `limits.output_bytes` | 4096 | bytes of the same; at least 512 |
| `limits.tool_calls_per_response` | 8 | tool calls one answer of the model may hold; the ones beyond are not run. Greater than 0 |
| `limits.tool_calls` | 24 | tool calls in one model call, all rounds together; greater than 0 |
| `limits.model_call_timeout` | `5m` | time one model call may take in all, as `90s` or `5m`; an `edit_from_words` step's own `timeout` replaces it. Greater than 0 |
| `limits.fixes_per_round` | 20 | edits one `fixes.json` may hold; a longer list is rejected whole. Greater than 0 |
| `limits.fix_bytes` | `1048576` | the largest `fixes.json`, and the largest file an `apply_fixes` edit may change; a bigger one is refused. Greater than 0 |

## `[judge]`

What happens when a run escalates.

| Key | Default | Meaning |
|---|---|---|
| `judge.mode` | `stop` | `stop`: the run waits for a verdict handed in from outside; `call`: the harness runs `judge.command` |
| `judge.command` | none | required for mode `call`; split into arguments like every command (no shell), then `{packet}` (the step's `packet_path`, required), `{round}` (the number of the judge round), `{run}` (the run id) and `{verdict_dir}` (the folder below) are replaced inside the arguments, so a path with spaces stays one argument. The command must match the `commands.allow` list like any other. It writes `verdict.md` and optionally `fixes.json` into `{verdict_dir}` |
| `judge.verdict_dir` | the round folder, `judge/round-<n>` of the run | the folder the judge writes `verdict.md` and `fixes.json` into and the harness reads them back from; `harness verdict` writes there too. `{packet}`, `{round}` and `{run}` are replaced (a relative path is relative to the working directory); a project whose judge answers inside the packet can say `{packet}`. It must lie in the workspace and is made if it does not exist. Both files are read without following links and must be regular files with one name; they are protected from edits by fix lists and the model |

## `[mcp]` and `[[mcp.servers]]`

MCP servers whose tools a model may be offered. A server is connected at the first step that
is allowed one of its tools (`model_tools` in the run sheet, `docs/runsheet.md`), never before,
and stopped when the run ends. One table per server.

| Key | Default | Meaning |
|---|---|---|
| `mcp.call_timeout` | `1m` | the longest connecting to a server, listing its tools, and each tool call may take; a call that takes longer is a tool error for the model |
| `mcp.sheets` | none | the run sheets `harness mcp` may start for a caller: globs relative to the workspace root (`sheets/*.yaml`; `*` does not match `/`). Empty: its `run` tool is refused. Files in the harness folder (runs, verdicts) and in the static part of `judge.verdict_dir` are refused whatever the list says. Fix lists and the model's edit tool may not change a file that matches the list, in any run |
| `mcp.servers.name` | required | unique name; tools are called `<name>.<tool>` |
| `mcp.servers.command` | none | program to start for a stdio server: no shell, in the workspace's working directory, in its own process group, which is killed at the end of the run |
| `mcp.servers.args` | none | arguments of `command` |
| `mcp.servers.env` | none | environment of `command`, a table of strings |
| `mcp.servers.url` | none | address of a server that speaks streamable HTTP |

Exactly one of `command` and `url` is required.

A server's tool list is untrusted: at most 256 tools in 16 pages are read, and a tool whose
input schema is over 16 KiB or does not describe an object is left out with a warning in the
run's events; a description over 1 KiB is cut. The harness checks a call's arguments only against
the basics of the tool's schema (types, required properties, enum, nested objects and arrays);
the server does the full validation.

A server comes from this file, which its owner wrote, so it is trusted to run: a stdio server is
**not** held to `commands.allow`, which binds what a run sheet and a model may start. What the
server answers is untrusted text and treated like command output (`docs/design.md` section 8).
