# Architecture

How the harness works inside, in pictures. [design.md](design.md) has the exact rules; this file
shows how the parts fit together and how a run moves through them. Diagrams are Mermaid
(rendered on GitHub and in most Markdown viewers). Parts marked *planned* are designed but not
built yet; see [TASKS.md](../TASKS.md) for the state.

**Keep it current:** a change that alters a picture below updates the picture in the same commit.

## 1. The big picture: who does what

The harness sits between a project's scripts and a small local model. It owns the process; the
model only gets small, framed questions. A cloud judge and the user stay in charge of quality.

```mermaid
flowchart LR
    subgraph Project["Project"]
        Sheet["run sheet<br/>(YAML)"]
        Conf["harness.toml"]
        Scripts["project scripts<br/>make, runners"]
    end

    subgraph Harness["harness (Go binary)"]
        Engine["step engine"]
        Exec["execx<br/>allowlist + runner"]
        Agent["agent<br/>one model call"]
        RunDir[("run folder<br/>state, events, logs")]
    end

    Model["local model<br/>Ollama: gpt-oss:20b"]
    Judge["cloud judge<br/>(Claude / GPT Sol)"]
    User(["user"])
    Coord["coordinator<br/>(Claude Code via MCP)"]

    Sheet --> Engine
    Conf --> Engine
    Engine --> Exec --> Scripts
    Engine -- "triage, edit in words<br/>(only on demand)" --> Agent --> Model
    Engine --> RunDir
    Engine -- "packet (judge step)" --> Judge
    Judge -- "verdict + fixes.json" --> Engine
    Engine -- "escalation" --> User
    Coord -- "run / status / submit_verdict" --> Engine
```

The main rule in one line: **the harness decides, the model assists.** Order, waiting, success
and limits are code; the model is never asked "are we done?".

## 2. Packages and their layers

Dependencies point downwards only. The lower layers know nothing about runs or models.

```mermaid
flowchart TB
    cmd["cmd/harness<br/>CLI (Kong) + hidden _job wrapper<br/>commands in pkg/cli (run, status, tail, resume, report, runs), pkg/logging"]

    subgraph L3["orchestration"]
        engine["engine<br/>step loop, kinds, on_fail, resume"]
        mcpserver["mcpserver *planned*<br/>harness mcp"]
        report["report<br/>report.md"]
    end

    subgraph L2["model side"]
        agent["agent<br/>tool loop, nudges, finish_step"]
        model["model<br/>Ollama / OpenAI / replay"]
        tools["tools<br/>read_excerpt, edit, finish_step"]
        mcpclient["mcpclient *planned*<br/>allowlisted MCP tools"]
    end

    subgraph L1["process and files"]
        execx["execx<br/>Split, Policy, Run, StartJob"]
        rundir["rundir<br/>state.json, events.jsonl, lock"]
        pathguard["pathguard<br/>paths inside the workspace"]
        expect["expect<br/>result checks"]
        capout["capout<br/>cap output for the model"]
    end

    subgraph L0["data"]
        runsheet["runsheet<br/>sheet + fixes types, vars"]
        config["config<br/>harness.toml"]
    end

    cmd --> engine & mcpserver & report
    mcpserver --> engine
    engine --> agent & execx & rundir & pathguard & expect & capout
    agent --> model & tools & mcpclient
    tools --> pathguard
    engine --> runsheet & config
    report --> rundir
```

| Layer | Packages | Job |
|---|---|---|
| data | `runsheet`, `config` | parse and validate what the project brings |
| process and files | `execx`, `pathguard`, `rundir`, `expect`, `capout` | run commands safely, keep state, check results |
| model side | `agent`, `model`, `tools`, `mcpclient` | one bounded conversation with the local model |
| orchestration | `engine`, `mcpserver`, `report` | drive a run; let others drive it |

## 3. A run, step by step

The engine walks the sheet in order. Every step ends with a check of the **real** output against
its `expect`; nothing else marks it done.

```mermaid
flowchart TD
    Start([step i]) --> Exec["run the step's kind<br/>command / long_command / edit / commit"]
    Exec --> Check{"expect passes?<br/>(exit code, last line,<br/>contains, files)"}
    Check -- yes --> Capture["apply captures,<br/>write state.json"] --> Next([step i+1])
    Check -- no --> Retry{"on_fail = retry<br/>and retries left?"}
    Retry -- yes --> Exec
    Retry -- no --> Triage{"triage allowed?<br/>(Triager set, limit not reached)"}
    Triage -- yes --> Ask["one model call<br/>(fresh conversation)"]
    Ask --> Decision{"decision"}
    Decision -- "retry, a retry left" --> Exec
    Decision -- "fix + fix_id<br/>(counts as one retry)" --> Fix["apply known_fixes entry"] --> Exec
    Decision -- "retry without retries left,<br/>escalate / done / error" --> OnFail
    Triage -- no --> OnFail{"on_fail"}
    OnFail -- stop --> Stop["write incident file"] --> Stopped(["stopped, exit 2"])
    OnFail -- "escalate / retry" --> Esc["write incident file"] --> Escalated(["escalated, exit 3"])
```

A triage answer of `done` is treated as `escalate`: the model can't declare success (F3 in
[requirements.md](requirements.md) §3).

### Run states

`state.json` holds one of these; every change is written atomically before the next action.

```mermaid
stateDiagram-v2
    [*] --> running: harness run
    running --> waiting_job: long_command started
    waiting_job --> running: job ended (the step then passes or fails)
    running --> done: last step passed
    running --> stopped: on_fail stop
    running --> escalated: escalation
    escalated --> running: resume (also after a judge verdict was handed in)
    stopped --> running: resume
    note right of waiting_job
        If the harness dies here, the job keeps running.
        harness resume re-attaches and keeps waiting.
    end note
    done --> [*]
```

`running` and `waiting_job` also stay in `state.json` when the harness process is interrupted
(SIGINT/SIGTERM, exit 4) or killed; `harness status` tells such a run from a driven one by
trying the run's lock.

### What the CLI does around a run

`harness run` and `harness resume` drive the engine in their own process and show the run by
following `events.jsonl`, the same file `harness tail` reads and a detached run writes into.

```mermaid
sequenceDiagram
    autonumber
    participant U as person / coordinator
    participant C as harness run
    participant E as engine (same process)
    participant F as run folder
    participant J as job wrapper (own session)
    U->>C: harness run sheet.yaml
    C->>F: create run folder, print run id
    C->>E: Run(ctx)
    E->>F: state.json, events.jsonl
    loop every 200 ms
        C->>F: read new events, print lines
    end
    E->>J: start job (long_command)
    U-->>C: Ctrl-C (SIGINT)
    C->>E: cancel ctx
    C-->>U: interrupted, exit 4
    Note over J,F: the job keeps running, state.json says waiting_job
    U->>C: harness resume id
    C->>E: Resume(ctx)
    E->>J: re-attach, read exit file
    E->>F: events, state.json (done)
    C-->>U: result line, exit 0
```

`harness run --detach` makes the run folder, starts a second `harness run --run-id <id>` in its
own session with its output in `harness-<n>.log`, and returns once that process has written
`state.json`.

### A judge round

A `judge` step never retries and never stops quietly: whatever fails in it escalates (AT 3). A
round builds the packet, checks its summary, and then either waits for a verdict (mode `stop`)
or asks the judge command (mode `call`). The verdict is read the same way in both; a run that
waited comes back by `harness resume` and goes straight to the verdict, without building the
packet again.

```mermaid
flowchart TD
    J([judge step]) --> Wait{"state.json:<br/>judge_wait for this step?"}
    Wait -- yes --> Read
    Wait -- no --> Limit{"judge_round below<br/>limits.judge_rounds?"}
    Limit -- no --> Esc
    Limit -- yes --> Packet["run the packet command,<br/>check its expect and the<br/>summary's PASS lines (checks)"]
    Packet -- failed --> Esc
    Packet -- ok --> Round["judge/round-n/request.md,<br/>verdict folder made,<br/>judge_round = n"]
    Round --> Mode{"judge.mode"}
    Mode -- stop --> Set["judge_wait = round n"] --> Esc
    Mode -- call --> Call["run judge.command<br/>(no shell, {packet} {verdict_dir})"]
    Call -- "exit != 0" --> Esc
    Call --> Read{"verdict.md in the verdict<br/>folder (and fixes.json)"}
    Read -- "missing, stop mode" --> Esc
    Read -- "missing (call) or unusable" --> Esc
    Read -- APPROVED --> Pass(["next step"])
    Read -- "CHANGES REQUIRED<br/>+ valid fixes.json" --> Fix["pending_fixes = path"] --> Pass2(["next step:<br/>apply_fixes applies them"])
    Read -- "CHANGES REQUIRED,<br/>no fixes.json" --> Esc(["escalated, exit 3"])
    Person(["person or tool:<br/>harness verdict, then<br/>harness resume"]) -.-> Read
```

### Applying a fix list (apply_fixes)

The step changes the project's files and then commits them, so it runs in a transaction kept in
`<run>/fixes/round-<n>/` (`txn.json` and the originals in `backup/`). The phase is written after
each stage; a resume looks at it first.

```mermaid
stateDiagram-v2
    [*] --> Backup: fix list valid, all exact edits fit in memory
    Backup --> applying: originals copied and fsynced, then txn.json
    applying --> applied: exact edits written, edit_from_words steps and their verify done
    applied --> verified: the step's own verify passed
    verified --> committing: HEAD recorded, net-changed files only
    committing --> committed: git commit made (trailer Harness-Run)
    verified --> committed: nothing changed, nothing to commit
    applying --> rolled_back: any failure, every file restored from backup
    applied --> rolled_back: any failure
    verified --> rolled_back: any failure
    committing --> rolled_back: commit failed
    rolled_back --> [*]: step fails, retry starts afresh
    committed --> [*]: step passes, pending_fixes cleared

    note right of applying
        A resume in applying, applied or verified restores every file
        and starts over. In committing it checks HEAD for the trailer:
        found means committed, else unstage, restore, start over.
        A restore that fails: recovery_required, no retry, no triage.
    end note
```

## 4. Long jobs: detached, crash-safe, never polled by the model

A full run can take hours, so the harness starts it detached and waits for events. The model is
not involved at all while waiting (F5 in requirements.md §3).

```mermaid
sequenceDiagram
    autonumber
    participant E as engine
    participant S as status command
    participant W as harness _job (wrapper)
    participant J as job (project script)
    participant F as run folder

    E->>S: status (before start)
    S-->>E: "STATUS run=old ... next: done"
    Note over E: baseline id = old<br/>done/fail ignored here
    E->>F: (a) state.json: waiting_job, job phase "launching" + paths
    E->>W: (b) setsid, stdin /dev/null, --go-file
    Note over W: waits for the go file,<br/>starts nothing yet
    E->>F: (c) state.json: PID + start time + boot id, phase "started"
    E->>F: (d) state.json: phase "releasing" (fsynced): from here the job may have run
    E->>F: (e) create step-attempt.exit.go, fsync it and its folder
    E->>F: (f) state.json: phase "running"
    W->>J: go file seen: start in its own process group
    loop every poll interval, and once after exit
        E->>S: status
        S-->>E: last line
        Note over E: id = baseline → not started yet<br/>new id → check fail, then done
    end
    J-->>W: exits with code n
    Note over E: after the exit: one more status,<br/>within settle (default 1m)
    W->>W: kill what's left of the group
    W->>F: write step-attempt.exit = n + end time (atomic)
    E->>F: read exit file, check expect on the job log
    E->>F: state.json: running, next step
```

If the harness dies in the middle, the job keeps running (its own session). `harness resume`
takes the lock, reads the PID, start time and boot id from `state.json`, and either keeps
waiting (`Alive`) or reads the exit file the wrapper left behind. A crash before step (d)
leaves a wrapper that never gets its go file: the resume abandons that attempt and starts a new
one. From phase `releasing` on the job may have run, so the resume never abandons it: it
re-attaches, or judges the exit file (none and the wrapper gone = `killed`), so no job runs
twice. Signals to the wrapper go through a pidfd that is opened before the identity check. When the engine decides a job failed it saves that verdict in
`state.json` before it signals the wrapper, and the verdict wins on a resume.

### The "fresh" rule (F1, F2)

```mermaid
flowchart LR
    Pre["status before start"] -->|"id → baseline<br/>(may be empty)"| Started["job started"]
    Started --> Poll["status after start"]
    Poll --> Same{"id = baseline<br/>or no id?"}
    Same -- yes --> Wait["not started yet:<br/>keep waiting"] --> Poll
    Same -- no --> Fail{"fail pattern?"}
    Fail -- yes --> Failed(["step failed"])
    Fail -- no --> Done{"done pattern<br/>on last line?"}
    Done -- yes --> Ok(["done for the new run"])
    Done -- no --> Poll
    Wait -. "job ended and id still<br/>= baseline after settle (1m)" .-> Stale(["failed:<br/>stale_or_not_fresh"])
```

## 5. One model call

Each call is a fresh conversation with only what that decision needs. It must end with a valid
`finish_step`; everything else is answered with a nudge, and limits end it. The engine calls the
agent for triage after a failed step and for `edit_from_words` steps; the agent asks a
`model.Client` (Ollama, OpenAI-compatible or the replay used by tests) and runs the tools. MCP
tools are planned (task 5).

```mermaid
sequenceDiagram
    autonumber
    participant E as engine
    participant A as agent
    participant C as model client
    participant T as tools

    E->>A: Call: step id and title, task text,<br/>last result line, capped output (≤ 40 lines, 4 KB)
    A->>C: Chat: system + user message, tool definitions
    loop until a valid finish_step, or limits reached
        C-->>A: answer: tool calls or text, tokens, timings
        alt read_excerpt / edit
            A->>T: run it (named files only, path-guarded)
            T-->>A: result (capped like command output)
            A->>C: Chat: + tool result
        else finish_step
            A->>T: ParseFinish (step_id, decision, notes ≤ 300, fix_id)
            alt valid
                A-->>E: Result: decision, fix_id, result line, notes
            else invalid
                A->>C: Chat: + error, nudge "Call finish_step for step X now: ..."
                Note over A: counts as a nudge
            end
        else text only
            A->>C: Chat: + nudge "Call finish_step for step X now: ..."
            Note over A: nudges ≤ limits.nudges (2) per call
        end
    end
    A-->>E: nudges used up → no_finish_step / invalid_answer,<br/>too many tool rounds or calls → limit,<br/>deadline or server down → error
    Note over A: every answer: model_call event; the end: model_result event;<br/>whole conversation → model/step-n.json
```

The engine never believes the answer: a triage `retry` or `fix` only runs the step again (its
`expect` decides), a triage `done` counts as `escalate`, and an `edit_from_words` step passes
only if its `verify` does.

## 6. Safety layers

A command or a file access has to pass every layer. The lower ones hold even if a sheet's
allowlist is too loose.

```mermaid
flowchart TB
    In["command line from the sheet<br/>(vars expanded, captures quoted in regexes)"]
    In --> Split["Split: no shell<br/>pipes, ; and &, redirects, $, backticks,<br/>globs * ?, backslash, parentheses, ~, newlines → error"]
    Split --> Deny["built-in denies<br/>shells, interpreters, rm, sudo, network,<br/>package managers, podman/docker"]
    Deny --> Git["git: read-only subcommands only,<br/>no --output / --ext-diff / --textconv"]
    Git --> Allow["allowlist argv patterns<br/>from harness.toml"]
    Allow --> Run["Run in the workspace cwd,<br/>own process group, timeout,<br/>group cleaned on every exit,<br/>clean git environment for git"]

    File["file path (edit, excerpt, commit)"] --> Guard["pathguard: inside root,<br/>outside deny paths,<br/>symlinks resolved"]
    Guard --> Open["model's files and edit:<br/>openat2 beneath the root,<br/>no symlinks, kernel-checked"]
    Open --> Write["atomic write,<br/>dropped if the file changed"]
```

Known limits (design §7): an allowed project script can write anywhere; descendants that leave
the process group via `setsid` are not tracked; the gap between a path check and its use; a
repository's own `.git/config`; kernels without pidfds.

## 7. MCP in both directions

```mermaid
flowchart LR
    subgraph Out["harness as MCP client"]
        Srv1["MCP server A"]
        Srv2["MCP server B"]
    end
    Coord["Claude Code /<br/>coordinator"] -- "harness mcp (stdio):<br/>run, status, resume,<br/>report, submit_verdict, list_runs" --> H["harness"]
    H -- "tools filtered by the<br/>step's model_tools" --> Srv1 & Srv2
    H -- "offers allowlisted<br/>MCP tools" --> M["local model"]
```

- **Client:** servers from `[[mcp.servers]]`, connected at the first model call that is allowed
  one of their tools; a step's `model_tools` decides which tools the model sees; arguments are
  checked against the tool's schema, each call has a deadline, results are escaped and capped
  like any output, and a failing server is a tool error. A stdio server is a child in its own
  process group, killed at the end of the run. Each call is an `mcp_call` event.
- **Server:** a coordinator starts runs (detached, gets the run id back), reads status and
  the run list, resumes runs and reads their report. Inputs are validated and paths stay inside
  the workspace. `submit_verdict` hands in the judge verdict of a run that waits in judge mode
  `stop` and resumes it in the background; all writers take the run lock.

## 8. The run folder

Everything a run does is on disk, so it can be resumed, inspected and measured.

```
<workspace>/harness/runs/<YYYYMMDD-HHMMSS>/
├── lock                     flock held by the driving process
├── state.json               current step, status, counters, job PID, captures
├── events.jsonl             one event per action (the source for report.md)
├── outputs/
│   ├── <step>-<n>.log       full command output, attempt n (<step>-verify-<n>.log for a verify)
│   └── <step>-<n>.exit      exit code written by the _job wrapper
├── model/<step>-<n>.json    each model conversation
├── incidents/<nn>-<step>.md why a step stopped or escalated
├── judge/round-<n>/         request.md, verdict.md, fixes.json of each judge round
└── report.md                metrics: steps, failures caught, tokens, time (pkg/report)
```

## 9. People in the loop: chat, web UI, VS Code *(planned, R17-R20)*

People use the same engine and the same guarded tools as the model. One local server,
`harness serve`, is the only way the front ends reach it; the files on disk stay the source of
truth, so the server can restart without losing a run or a session.

```mermaid
flowchart LR
    Web["web UI<br/>(browser)"] -- "REST + SSE" --> Serve
    Ext["VS Code extension"] -- "REST + SSE" --> Serve
    CLI["harness CLI"] --> Engine
    Serve["harness serve<br/>127.0.0.1, token"] --> Engine["engine (runs)"] & Session["session (chat)"]
    Session --> Agent["agent + tools<br/>(same guards)"]
    Engine --> Agent
    Serve -. "detached harness run" .-> Engine
    Engine & Session --> Disk[("run and session<br/>folders")]
    Serve -- "follows events.jsonl" --> Disk
    Agent -- "role router (R21)" --> Local["local model"] & Ext["external model<br/>(Claude API)"]
```

Each kind of model work is a role (executor, triage, chat, compaction, summary, judge) mapped to
a model profile or a fallback chain, so critical work like context compaction can use Claude
while the routine work stays local (R21).

A chat turn with a permission prompt:

```mermaid
sequenceDiagram
    autonumber
    participant P as person (web UI / VS Code)
    participant S as harness serve
    participant C as session
    participant M as local model

    P->>S: message
    S->>C: append, run a turn
    C->>M: conversation (compacted to fit the context)
    M-->>C: tool call: edit(file, old, new)
    C->>S: permission request (id, real diff, file hash)
    S-->>P: SSE: permission_request
    Note over P: VS Code opens a native diff editor
    P->>S: answer for that request id:<br/>allow_once / allow_session / deny + note
    S->>C: answer
    C->>C: re-check the hash, apply through pathguard
    C->>M: tool result
    M-->>C: text answer (streamed as deltas)
    C-->>P: SSE: delta ... turn_end
```

## 10. Getting better: LoRA adapters from the harness's own data *(planned, R22)*

Every model call is recorded with the outcome the harness checked. That makes the harness its
own data source: verified calls (and answers from external fallback models, as a teacher)
become a dataset, an external trainer makes an adapter, and the harness only promotes it when a
replay of held-out calls shows it beats the base model.

```mermaid
flowchart LR
    Runs[("recorded calls<br/>+ checked outcomes")] --> DS["dataset<br/>(verified only)"]
    DS --> Train["external trainer"] --> Ad["adapter"]
    Ad --> Eval{"eval gate:<br/>better than base?"}
    Eval -- yes --> Prof["new model profile"] --> Roles["roles (R21)"]
    Eval -- no --> Rej["rejected"]
    Roles -. "more runs, more data" .-> Runs
```

Details and the research behind the choices: [design.md](design.md) §12.

## 11. Sandbox: every command in a container *(plain `command` steps built; R23)*

Every attempt of every step runs in a rootless podman container of its own, from the
project's image, never on the host root. When the command ends the container ends, and with
it everything the command started. The workspace is writable, but its git metadata, the
config, sheets and fix lists are read-only inside and `harness/` is hidden; listed host paths
are read-only. conmon writes the log and keeps the exit code from outside. The harness only
stops or removes containers whose id it recorded. One run at a time uses containers in a
workspace (a lock), and a run does not start while a container of another run may still run
(a list of container ids, checked against podman).

```mermaid
flowchart LR
    Engine["engine<br/>(policy check)"] --> Adm["admission<br/>harness/workspace.lock,<br/>harness/active.json"]
    Engine --> Sbx["pkg/sandbox<br/>(Lifecycle, Plan)"]
    Adm -. "ask about listed ids" .-> Pod
    Sbx -- "create, save id,<br/>init, check cgroup,<br/>start, inspect, rm" --> Pod["podman"]
    Pod --> Ctr["container per attempt<br/>harness-&lt;owner&gt;-&lt;step&gt;-&lt;n&gt;<br/>(podman-init as PID 1)"]
    Ctr -- "rw" --> WS[("workspace")]
    Ctr -. "ro" .-> Ro[(".git, config, sheets,<br/>listed host paths")]
    Ctr -. "hidden" .-> H[("harness/")]
    Ctr -. "none unless asked" .-> Net(("network"))
    Conmon["conmon"] -- "log, exit code" --> Run[("run folder")]
    Ctr --- Conmon
```

Built so far: plain `command` steps (`mode = "off"` by default until the rest lands: long
jobs and their watcher, the disk watch, the socket walk, the identity checks). The picture
is the same for them.

A native backend from kernel features (namespaces, systemd user scopes) is designed as the
fallback for machines without podman.

Details: [design.md](design.md) §14.
