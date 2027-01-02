---
title: CLI workflow output, exit codes, and noninteractive mode
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [inkunactl, engine, cli, security]
status: draft
---

# CLI workflow output, exit codes, and noninteractive mode

`inkunactl workflow` drives Inkuna's headless engine (`pkg/engine`) from a terminal or a CI job without the desktop app. [ci.md](ci.md) has jobs to copy. This document specifies the machine-readable output contract (`--json` and `--jsonl`), stdout and stderr separation, process exit codes, noninteractive approval inputs, and secret redaction that `cmd/inkunactl` enforces. [ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md) decides foreground run ownership and checkpoints, [ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md) decides how approvals bind to plans and decisions, and [ADR-017](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/017-cli-output-exit-codes-noninteractive.md) records the contract decisions below.

## Commands

Each command takes its flags before or after its arguments. `INKUNA_DATA_DIR` chooses the data directory, as it does for the app.

- **The commands that change state** (`plan`, `approve`, `run`, `resume`, and `cancel`) open an engine on the data directory, own what they start or reopen in the foreground, and close the engine before they exit ([ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md)). While the desktop app or another `inkunactl` holds the directory they fail at once with exit code `1` (`data_dir_in_use`). The message says to quit the app or set `INKUNA_DATA_DIR`.
- **The commands that only read** (`status`, `events`, and `decisions`) open the database read-only through `engine.OpenReader` and take no lock, so they work beside the desktop app or a run another `inkunactl` owns.

| Command | What it does | `--json` `result` |
| --- | --- | --- |
| `workflow validate FILE` | Validates a workflow specification. Without `--json` it prints `{"valid":true,"steps":N}`. | `{"valid", "steps"}` |
| `workflow plan [--project ID\|PATH] [--title TEXT] [--kind KIND] [--criterion TEXT]... [--constraint TEXT]... [--label NAME]... [--rule NAME] [--restaff] OBJECTIVE` | Plans a task without starting it, and exits `0`. `--project` takes a project's ID or a path in its repository, and defaults to the repository holding the current directory. `--kind` defaults to `implementation`. | `Plan` |
| `workflow plan --from RUN_ID` | Plans a rerun of a stopped (failed, cancelled, or interrupted) run, from the plan it ran ([ADR-013](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/013-rerun-plans.md)). | `Plan` |
| `workflow approve --plan PLAN_ID --digest SHA256` | Approves that version of the plan, and exits `0`. It starts nothing. | `Approval` |
| `workflow approve --run RUN_ID --decision ID --stage STAGE --round N (--approve \| --request-changes TEXT [--to STAGE])` | Answers the run's review gate as the caller saw it, then follows the run in the foreground to its end or its next gate. `--to` defaults to the stage the review sends changes to. | `Run` |
| `workflow run --approval APPROVAL_ID` | Starts a run from a pending approval and follows it. | `Run` |
| `workflow run --plan PLAN_ID --digest SHA256` | Approves that version of the plan, starts it, and follows it. With `--approval` or `--plan`, the task flags (`--project`, `--title`, `--kind`, `--criterion`, `--constraint`, `--label`, `--rule`, `--restaff`, `--from`) are refused with exit code `2`: the plan is already made, and they would not change it. | `Run` |
| `workflow run [plan flags] OBJECTIVE` | Plans the task. With a terminal, it shows the plan and asks whether to approve it and start it. Without one, it exits `4` with the plan ([Plan approvals](#plan-approvals)). | `Run`, or `Plan` when paused |
| `workflow run --dry-run [plan flags] OBJECTIVE` | Plans the task, prints the plan, and exits `0`. It saves and starts nothing ([Dry runs](#dry-runs)). | `DryRun` |
| `workflow run --approval ID --round N [--start-over]` | Starts an approved rerun plan: by default it resumes the stopped run in place; with `--start-over` it starts a new run. `N` is the round the run stopped in. | `Run` |
| `workflow run --from RUN_ID --round N [--start-over]` | Plans a rerun of the stopped run and, once approved, starts it as above. `--round` is required: it is the round you saw the run stop in, so a retry under the same `--operation-id` sends the same requests after the run has moved on. | `Run`, or `Plan` when paused |
| `workflow resume --round N [--discard [--change PATH]...] RUN_ID` | Resumes a stopped run where it stopped, under its own plan, and follows it. `N` is the round you saw it stop in, so a second resume of the same stop is refused. | `Run` |
| `workflow cancel RUN_ID` | Cancels a run no process is driving, such as one paused at its review gate. It exits `0` with the cancelled run. | `Run` |
| `workflow status RUN_ID` | Reads one run. It exits `0` whatever the run's state, since it only reports where the run is. | `Run` |
| `workflow status [--project ID] [--state STATE]... [--limit N] [--after CURSOR]` | Lists runs, newest first, a page at a time. `--after` takes the page's `next`. | `RunPage` |
| `workflow events [--after CURSOR] [--follow [--timeout DURATION]] RUN_ID` | Prints the run's events after the cursor. Without `--follow` it stops at the last event stored when it was asked, even while the run is live. With `--follow` it waits for each event the run's owner stores, and ends when the run does, or at `--timeout` ([Time limits](#time-limits)). With `--jsonl` each event is a line on stdout; without it, a line per event gives its number, time, kind, stage, and outcome. | `{"events": [...], "cursor"}` |
| `workflow decisions [--state pending\|answered\|cancelled]... [--run RUN_ID] [--project ID]` | Lists what runs wait on a person for, and what was decided, oldest first. | `[]Decision` |

A run, state, or cursor the engine does not know is refused with exit code `2` (`not_found` or `invalid`), and so is an `--after` cursor past the run's last event, which no event of the run gave. A data directory with no database fails with exit code `1`, and nothing is created there.

### Following a run

`run`, `approve` of a gate, and `resume` follow the run they start or reopen, reading `RunEvents` until it ends or pauses:

- **Progress.** Under `--jsonl` each event is a line on stdout. In human mode each event is a line on stderr, and stdout gets the run's summary when it stops. Under `--json` nothing is written until the one envelope at the end.
- **Review gates.** With a terminal, the CLI shows the review and asks, one at a time, reading what is pending again after each answer (approving one review resolves all of the run's reviews): approve, request changes (when the review names a stage to send them to), or leave it paused. Without a terminal, or with `--no-wait`, the run stays paused at its gate, the engine closes, and the CLI exits `4`. stderr shows the `workflow approve` command that reopens it. A review counts once the run is at it: the engine records a review's question a moment before it moves the run to `reviewing` and logs its `run.waiting`, and the CLI follows the run to that event, so a paused run is always reported `reviewing`, with `run.waiting` its last event.
- **Mid-step questions** (`input`, `permission`, `sign-in`, `check`). With a terminal, the CLI asks them. Without one, it answers them from `--answers` ([below](#mid-step-decision-answers---answers-file)). One that no answer names, or that the engine refuses, cancels the run, which exits `5` (`needs_input`) or with the refusal's code.
- **Signals.** The first `SIGINT`, `SIGTERM`, or `SIGHUP` cancels the run, even while the CLI is asking the person something ([Ctrl-C](#ctrl-c)). The run ends cancelled, with its finished stages kept, the CLI exits `3`, and stderr shows the `workflow resume` command that resumes it in place. A run that ends failed or interrupted gets the same hint.
- **Operation IDs.** Every request the command sends has an operation ID under one key per invocation, such as `cli-<random>:start`. `--operation-id KEY` names the key, so a retried command sends the same requests and gets back what the first sent got ([engine-api.md](engine-api.md#the-cli)).

### Dry runs

`workflow run --dry-run` shows what `workflow run` would plan for a task, without leaving anything to clean up:

- **Nothing to start.** It saves no task and no plan, asks no policy, and makes no approval, run, branch, or worktree. To keep the plan and start it later, use `workflow plan`.
- **The planning is real.** It makes the same model calls `workflow plan` does, and they cost the same. `cost` says what they used, and each call is recorded in the usage history.
- **Planning the task next is cheaper.** The staffing decision is kept as any plan's is ([agents.md](agents.md)), so planning the same task again reuses it until something that decides it changes. `--restaff` asks again.
- **It holds the data directory** while it plans, as every command that plans does, so it is refused while the desktop app is open on the same one.

It takes the flags that describe a task, `--json`, and `--timeout`. Any other flag of `workflow run` is refused with exit code `2` rather than ignored. `--jsonl` is one of them, since there is no run to have events, and so is `--from`, since a rerun's plan is the one its run ran.

`result` holds the plan's `project`, `title`, `rule`, `stages`, `notes`, `configurationHash`, `cost`, and `document`. It has no `id`, `digest`, or `task`: nothing was stored for them to name.

### What a plan checks

A plan's `evaluation` stages list the `commands` they will run, in `stages` and in human output: their rule's, or those [found in the repository](rules.md#detected-checks). A run whose plan has an evaluation stage without any names it in `nothingChecked`. The stage completes, and human output and the stderr of a run paused for review say that nothing was checked, so it is not read as a pass.

### Configuration hash

Plans, dry runs, and runs carry `configurationHash`, a SHA-256 over what was configured: the rules, agents, skills, runtimes, limits, and the rest that [ADR-022](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/022-run-manifest.md#the-configuration-hash) lists. Two with the same hash were made under the same configuration.

- A plan's is from when it was planned. A run's is from when it last started or was continued, so a resumed run can carry another than it began with. When a run's differs from its plan's, something changed in between.
- Approving a plan that proposes branching settings writes them to `.inkuna/branching.yaml`, which is such a change.
- It is left out when the configuration could not be read, and for plans and runs from before it was kept.

`run` and `resume` write the run's ID, round, and hash on stderr as soon as it starts, in every output mode:

```text
inkunactl: run run_01J... started, round 1 (configuration 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08)
```

The run manifest lists the digest of each part, to see what changed.

### Ctrl-C

Every command that changes state (`plan`, `approve`, `run`, `resume`, and `cancel`) listens for `SIGINT`, `SIGTERM`, and `SIGHUP` from before its engine opens until after it closes, so none of them leaves a worker running:

| When the signal comes | What happens | Exit code |
| --- | --- | --- |
| Planning | The planning calls end, and no plan is saved. | `3` |
| `workflow run` asks whether to approve the plan | Nothing starts. The plan stays saved, `result` holds it, and stderr shows the command that starts it. | `3` |
| Approving, starting, resuming, or answering, before the engine has recorded it | It does not happen: nothing starts, and a run at its gate stays there. Once recorded, it counts as a run that is going. | `3` |
| A run is going, or the CLI asks about one | The run is cancelled, with its finished stages kept, and stderr shows how to resume it. | `3` |

A run that finished or failed before the signal reached it is reported as it ended. Workers get a few seconds to stop on their own. A second signal ends them at once; the run is still stored as cancelled, and can be resumed. A third ends `inkunactl` itself, should closing the engine hang; the next Inkuna to open the data directory then ends what was left running and marks the run interrupted. The read commands hold nothing open, so a signal simply ends them.

A stderr nobody reads, such as a full pipe, does not keep a stopped command from ending. It gives stderr five seconds to take what it says, then drops the rest and still reports the result on stdout.

### Time limits

Every wait has a limit. Both flags take a duration such as `90s` or `2h`, and zero or less is refused with exit code `2`.

| Flag | Commands | Limits | Default |
| --- | --- | --- | --- |
| `--timeout` | `plan`, `approve`, `run`, `resume`, `cancel`, and `events --follow` | The whole command | `24h` |
| `--wait-timeout` | `approve`, `run`, and `resume` | Each prompt, from when it is shown until it is answered | `timeouts.approval` in `inkuna.yaml` ([configuration.md](configuration.md)), which is `15m` unless set |

What a limit does depends on what it found the command doing:

| Limit reached while | What happens | Exit code |
| --- | --- | --- |
| Planning | The planning calls end, and no plan is saved. | `6` |
| Asking whether to approve a plan | The plan stays saved and unapproved, as if the answer were no. | `4` |
| Approving, starting, resuming, or answering, before the engine has recorded it | It does not happen, as with Ctrl-C. | `6` |
| A run is going | The run is cancelled and can be resumed, as with Ctrl-C. | `6` |
| Asking about a review | The run stays paused at its gate, which outlives the command. | `4` |
| Asking a mid-step question | The run is cancelled and can be resumed: a question cannot outlive the engine. | `6` |
| `events --follow` | Only the following stops. `result` holds the events read and the cursor to follow on from, and the run goes on. | `6` |

`--timeout` measures this command, not the run: time at a prompt counts, and a resumed run starts a new one. To limit the run's own working time, calls, or cost, set `limits.run` ([budgets.md](budgets.md)).

## Output streams and modes

Every `inkunactl workflow` command separates results from diagnostics:

| Stream | Carries | Never carries |
| --- | --- | --- |
| `stdout` | Primary command output: one JSON envelope (`--json`), one `pkg/event.Event` per line (`--jsonl`), or primary human-readable output (default). | Progress lines, interactive prompts, warnings, resume hints, or raw secrets. |
| `stderr` | Progress updates, interactive prompts, warnings, resume instructions, and human-readable error diagnostics (in default and `--jsonl` modes). | Structured JSON results, event streams, or raw secrets. |

Three output modes are supported:

| Flag | Stdout format | Supported commands | Error reporting |
| --- | --- | --- | --- |
| *(default)* | Human-readable summary | All `workflow` commands | Redacted `inkunactl: <message>` on stderr |
| `--json` | Exactly one `schemaVersion: 1` JSON object | All `workflow` commands | Encoded in the JSON object's `error` field on stdout (not duplicated on stderr) |
| `--jsonl` | Raw `pkg/event.Event` JSON lines, flushed per event | Streaming commands (`run`, `approve`, `resume`, `events`) | Redacted `inkunactl: <message>` on stderr; stdout stops after the last emitted event |

`--json` and `--jsonl` are mutually exclusive. Passing both, or passing `--jsonl` to a command that does not stream run events (`plan`, `status`, `decisions`, `validate`), fails before opening the engine with exit code `2`.

```mermaid
flowchart LR
    cmd["inkunactl workflow ..."] --> mode{"Output mode"}
    mode -->|"--json"| redactJSON["Redact strings before encode + final byte check"]
    redactJSON --> jsonOut["stdout: one Result envelope"]
    mode -->|"--jsonl"| redactJSONL["Redact strings before encode + final byte check"]
    redactJSONL --> jsonlOut["stdout: pkg/event.Event lines"]
    mode -->|"default"| redactHuman["Line-buffered redacting writer"]
    redactHuman --> humanOut["stdout: human summary"]
    cmd --> diag["Progress, prompts, warnings, diagnostics"]
    diag --> redactErr["Line-buffered redacting writer"]
    redactErr --> errOut["stderr"]
```

## `--json` result envelope

Under `--json`, every invocation writes one JSON object to stdout, regardless of whether the command succeeded, paused, needed input, was cancelled, timed out, or failed.

| Field | Required | Type | Meaning |
| --- | --- | --- | --- |
| `schemaVersion` | yes | integer | Envelope schema version. Currently `1`. |
| `command` | yes | string | Canonical subcommand name (for example `"workflow run"`, `"workflow plan"`, `"workflow approve"`). |
| `status` | yes | string | Closed-set outcome: `"ok"`, `"failed"`, `"invalid"`, `"cancelled"`, `"paused"`, `"needs_input"`, or `"timed_out"`. |
| `exitCode` | yes | integer | Process exit code (`0`–`6`), matching `status` one-to-one. |
| `result` | no | object or array | Typed payload from `pkg/engine` (`Plan`, `Approval`, `Run`, `RunPage`, `[]Decision`) or validation result. Omitted when no object exists. On `"needs_input"`, `result` is the `Run` in state `"cancelled"`. |
| `awaiting` | no | string | Present when `status` is `"paused"` or `"needs_input"`. Closed set: `"plan_approval"` or `"decision"`. |
| `pending` | no | `[]engine.Decision` | Present when `awaiting` is `"decision"`: on `"paused"`, the pending decisions waiting at the gate (`state: "pending"`); on `"needs_input"`, the decisions the CLI could not answer, as stored when it stopped (`state: "cancelled"`, because the run was cancelled). |
| `error` | no | object | Present on `"failed"`, `"invalid"`, and `"needs_input"` (and optionally on `"cancelled"` or `"timed_out"`). See [Error object](#error-object). |

### Error object

| Field | Required | Type | Meaning |
| --- | --- | --- | --- |
| `code` | yes | string | Machine-readable error code (open set). |
| `message` | yes | string | Redacted, human-readable explanation. |
| `policy` | no | string | Name of the policy that refused, when `*engine.Refusal.Policy` is set. |

Standard `error.code` values map directly from `pkg/engine` errors and CLI conditions:

| `error.code` | Source | Exit code |
| --- | --- | --- |
| `invalid`, `state`, `policy`, `approval`, `budget` | `*engine.Refusal.Code` | `2` |
| `plan_changed` | `engine.ErrPlanChanged` | `2` |
| `not_found` | `engine.ErrNotFound` | `2` |
| `operation_conflict` | `engine.ErrOperationConflict` | `2` |
| `cursor_expired` | `engine.ErrCursorExpired` | `2` |
| `usage` | Bad CLI flags, arguments, or invalid `--answers` file | `2` |
| `data_dir_in_use` | `engine.ErrDataDirInUse` | `1` |
| `closed` | `engine.ErrClosed` | `1` |
| `run_failed` | Run ended in `engine.RunFailed` | `1` |
| `run_interrupted` | Run ended in `engine.RunInterrupted` | `1` |
| `internal` | Unexpected engine, storage, or I/O failure | `1` |
| `cancelled` | Signal cancellation or `engine.RunCancelled` | `3` |
| `needs_input` | Mid-step decision had no matching noninteractive answer | `5` |
| `timed_out` | `--timeout` or `--wait-timeout` expired ([Time limits](#time-limits)) | `6` |

`engine.ErrSubscriberBehind` is handled internally by resubscribing from the last cursor and never reaches the caller.

### Compatibility

Adding an optional field or a new `error.code` keeps `schemaVersion: 1`. Removing or renaming a field, changing a field's type or meaning, or adding a value to a closed set (`status`, `awaiting`) increments `schemaVersion`. Callers should ignore unknown fields and unknown `error.code` values.

The tests compare what every `workflow` command prints, in each status, with the recordings in `cmd/inkunactl/testdata/cli`, and the JSON of `sinks`, `version`, and `run manifest` with those in `testdata/other`. [testing.md](testing.md#recorded-cli-output) says how to record a change.

### Examples

A completed run:

```json
{
  "schemaVersion": 1,
  "command": "workflow run",
  "status": "ok",
  "exitCode": 0,
  "result": {
    "schemaVersion": 1,
    "id": "run_01J...",
    "plan": "plan_01J...",
    "digest": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    "configurationHash": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
    "project": "proj_01J...",
    "task": "task_01J...",
    "title": "Add health check endpoint",
    "state": "completed",
    "round": 1,
    "branch": "feature/health-check",
    "startedAt": "2026-12-18T21:00:00Z",
    "finishedAt": "2026-12-18T21:04:12Z",
    "cost": {
      "inputTokens": 12400,
      "cacheWriteTokens": 0,
      "cacheReadTokens": 4200,
      "outputTokens": 1850,
      "turns": 4
    },
    "elapsedMs": 252000,
    "activeMs": 248400,
    "limits": { "calls": 400, "costMicros": 20000000 },
    "used": { "calls": 6, "costMicros": 184300 },
    "lastEvent": "42"
  }
}
```

A run paused at a review gate in noninteractive mode (exit code `4`, never `0`):

```json
{
  "schemaVersion": 1,
  "command": "workflow run",
  "status": "paused",
  "exitCode": 4,
  "awaiting": "decision",
  "result": {
    "schemaVersion": 1,
    "id": "run_01J...",
    "plan": "plan_01J...",
    "digest": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    "configurationHash": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
    "project": "proj_01J...",
    "task": "task_01J...",
    "title": "Add health check endpoint",
    "state": "reviewing",
    "round": 1,
    "waiting": ["dec_01J..."],
    "startedAt": "2026-12-18T21:00:00Z",
    "cost": {
      "inputTokens": 12400,
      "cacheWriteTokens": 0,
      "cacheReadTokens": 4200,
      "outputTokens": 1850,
      "turns": 4
    }
  },
  "pending": [
    {
      "schemaVersion": 1,
      "id": "dec_01J...",
      "run": "run_01J...",
      "stage": "review",
      "round": 1,
      "kind": "review",
      "state": "pending",
      "askedBy": "rule:feature",
      "question": "Review changes before finishing",
      "target": "implement"
    }
  ]
}
```

A noninteractive `workflow run` stopped because a mid-step question had no matching answer (exit code `5`; `result` is the cancelled `Run` and `pending` holds the unanswered decision as stored in state `"cancelled"`):

```json
{
  "schemaVersion": 1,
  "command": "workflow run",
  "status": "needs_input",
  "exitCode": 5,
  "awaiting": "decision",
  "result": {
    "schemaVersion": 1,
    "id": "run_01J...",
    "plan": "plan_01J...",
    "digest": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    "configurationHash": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
    "project": "proj_01J...",
    "task": "task_01J...",
    "title": "Add health check endpoint",
    "state": "cancelled",
    "round": 1,
    "startedAt": "2026-12-18T21:00:00Z",
    "finishedAt": "2026-12-18T21:01:30Z",
    "cost": {
      "inputTokens": 6200,
      "cacheWriteTokens": 0,
      "cacheReadTokens": 1000,
      "outputTokens": 840,
      "turns": 2
    }
  },
  "pending": [
    {
      "schemaVersion": 1,
      "id": "dec_01J...",
      "run": "run_01J...",
      "stage": "implement",
      "round": 1,
      "kind": "input",
      "state": "cancelled",
      "askedBy": "implementer",
      "question": "Which port should the health endpoint listen on?"
    }
  ],
  "error": {
    "code": "needs_input",
    "message": "run stopped because a mid-step decision requires an explicit answer"
  }
}
```

A noninteractive `workflow run` that planned a task without an explicit plan approval (exit code `4`, never `0`):

```json
{
  "schemaVersion": 1,
  "command": "workflow run",
  "status": "paused",
  "exitCode": 4,
  "awaiting": "plan_approval",
  "result": {
    "schemaVersion": 1,
    "id": "plan_01J...",
    "digest": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    "configurationHash": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
    "project": "proj_01J...",
    "task": "task_01J...",
    "title": "Add health check endpoint",
    "stages": [
      {
        "id": "implement",
        "title": "Implement",
        "kind": "agent",
        "agent": "implementer",
        "runtime": "claude",
        "permission": "worktree-write"
      }
    ],
    "cost": {
      "inputTokens": 3100,
      "cacheWriteTokens": 0,
      "cacheReadTokens": 0,
      "outputTokens": 420,
      "turns": 1
    },
    "document": {}
  }
}
```

A policy refusal (exit code `2`):

```json
{
  "schemaVersion": 1,
  "command": "workflow approve",
  "status": "invalid",
  "exitCode": 2,
  "error": {
    "code": "policy",
    "policy": "require-tests",
    "message": "plan must include a verification stage"
  }
}
```

## `--jsonl` event stream

Under `--jsonl`, stdout emits one compact JSON object per line, flushed after each write. Every line is a `pkg/event.Event` (`schemaVersion: 1`) directly from `Engine.RunEvents` or the read-only event store — the same envelope `inkunactl run events` writes and [ADR-009](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/009-store-behind-an-interface.md) specifies:

```json
{"schemaVersion":1,"installation":"inst_01J...","run":"run_01J...","sequence":1,"time":"2026-12-18T21:00:00.123456Z","kind":"run.created","project":"proj_01J...","task":"task_01J...","round":1}
{"schemaVersion":1,"installation":"inst_01J...","run":"run_01J...","sequence":2,"time":"2026-12-18T21:00:00.123456Z","kind":"run.queued","project":"proj_01J...","task":"task_01J...","round":1}
{"schemaVersion":1,"installation":"inst_01J...","run":"run_01J...","sequence":3,"time":"2026-12-18T21:00:00.234567Z","kind":"run.dequeued","project":"proj_01J...","task":"task_01J...","round":1}
{"schemaVersion":1,"installation":"inst_01J...","run":"run_01J...","sequence":4,"time":"2026-12-18T21:00:00.234567Z","kind":"run.started","project":"proj_01J...","task":"task_01J...","round":1,"cause":"start"}
{"schemaVersion":1,"installation":"inst_01J...","run":"run_01J...","sequence":9,"time":"2026-12-18T21:02:15.000000Z","kind":"run.waiting","project":"proj_01J...","task":"task_01J...","round":1,"gate":{"kind":"review","stage":"review","id":"dec_01J..."}}
```

`--jsonl` never interleaves summary envelopes or diagnostic strings into stdout. When the command stops (completed, paused, needs input, cancelled, timed out, or failed), the exit code reports the outcome and stderr carries any human-readable reason.

## Exit codes

Every `inkunactl workflow` command exits with one of seven cross-platform codes:

| Code | Name | `--json` `status` | Meaning |
| --- | --- | --- | --- |
| `0` | `ExitOK` | `ok` | Command succeeded, and any foreground run reached `completed`. |
| `1` | `ExitFailed` | `failed` | Execution, runtime, storage, or environment failure (`RunFailed`, `RunInterrupted`, `ErrDataDirInUse`, `ErrClosed`, unexpected I/O or engine error). |
| `2` | `ExitInvalid` | `invalid` | Validation failure, bad flags or usage, invalid or ambiguous `--answers` file, `*engine.Refusal` (`invalid`, `state`, `policy`, `approval`, `budget`), `ErrPlanChanged`, `ErrNotFound`, `ErrOperationConflict`, or `ErrCursorExpired`. |
| `3` | `ExitCancelled` | `cancelled` | Foreground run was cancelled by signal (`SIGINT`, `SIGTERM`, or `SIGHUP` on Unix; Ctrl-C, Ctrl-Break, or console close on Windows) or ended in `RunCancelled`. |
| `4` | `ExitPaused` | `paused` | Stopped at an approval checkpoint: pending plan approval, or a review gate reached in noninteractive mode or with `--no-wait`, left paused, or not answered in time. |
| `5` | `ExitNeedsInput` | `needs_input` | Noninteractive run stopped because a mid-step decision (`input`, `permission`, `sign-in`, `check`) had no matching explicit answer. |
| `6` | `ExitTimedOut` | `timed_out` | `--timeout` expired, or nobody answered a mid-step question within `--wait-timeout` ([Time limits](#time-limits)). |

Note the distinction between driving a run and issuing a cancel command: `inkunactl workflow cancel RUN_ID` exits `0` (`ok`) when it successfully cancels the run, while a foreground `run`, `approve`, or `resume` whose run is cancelled exits `3` (`cancelled`).

## Noninteractive mode and explicit approvals

Noninteractive mode is active when `--non-interactive` is set or when stdin is not a terminal. In noninteractive mode:

1. **The CLI never prompts on stdin.**
2. **There is no blanket auto-approve option.** `inkunactl workflow` has no `--auto-approve`, `--yes`, or wildcard approval flag. Every approval must name what was inspected.
3. **For commands asked to start or advance a run (`run`, `approve` of a gate, `resume`), a pending approval is never reported as success.** Reaching an unapproved plan or a review gate always exits `4` (`paused`). `workflow plan`, which is only asked to produce a plan, exits `0` when planning succeeds.

```mermaid
sequenceDiagram
    participant CI as CI job or script
    participant CLI as inkunactl workflow
    participant E as engine.Local
    CI->>CLI: plan --json (task)
    CLI->>E: Plan(...)
    E-->>CLI: Plan (id, digest)
    CLI-->>CI: stdout JSON status=ok, exit 0
    CI->>CLI: approve --plan id --digest sha256 --json
    CLI->>E: Approve(id, sha256)
    E-->>CLI: Approval (id)
    CLI-->>CI: stdout JSON status=ok, exit 0
    CI->>CLI: run --approval id --non-interactive --answers answers.yaml --json
    CLI->>E: Start(approval) + RunEvents
    E-->>CLI: run.waiting (review gate)
    CLI->>E: Close()
    CLI-->>CI: stdout JSON status=paused, exit 4
    CI->>CLI: approve --run run_id --decision dec_id --stage review --round 1 --approve --json
    CLI->>E: Decide(...) + RunEvents
    E-->>CLI: run.finished (succeeded)
    CLI-->>CI: stdout JSON status=ok, exit 0
```

### Plan approvals

- `workflow plan` produces a `Plan` with its `id` and canonical `digest`, without starting a run, and exits `0`.
- `workflow approve --plan PLAN_ID --digest SHA256` calls `Engine.Approve` for that exact plan and digest ([ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md)).
- Without a terminal, `workflow run` starts a run only when given `--approval APPROVAL_ID` or an explicit `--plan PLAN_ID --digest SHA256`.
- Calling `workflow run` noninteractively with a new task and no explicit approval plans the task and exits `4` (`paused`, `awaiting: "plan_approval"`) with the `Plan` in `result`. stderr shows the `workflow run --plan ... --digest ...` command that starts it.
- With a terminal, `workflow run` given a new task shows the plan's stages and asks the person to approve that version. Anything but yes, or no answer within `--wait-timeout`, leaves it unapproved, and the command exits `4` as above.

### Review gates

Review gates are never answered from `--answers`: a pre-written review approval would approve changes nobody inspected ([ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md)), so `kind: review` in `--answers` is rejected at decode time with exit code `2`. In noninteractive mode (or with `--no-wait`), reaching a review gate leaves the run paused at the gate, closes the engine, and exits `4` (`paused`, `awaiting: "decision"`). Reopening uses `workflow approve --run RUN_ID --decision DECISION_ID --stage STAGE --round ROUND` (with `--approve` or `--request-changes`), naming the decision ID the caller inspected.

### Mid-step decision answers (`--answers FILE`)

When a noninteractive run needs to answer mid-step decisions, the caller passes `--answers FILE` (YAML or JSON). Go decodes and validates the file strictly before opening the engine and rejects unknown keys, missing required fields, forbidden kinds, or overlapping entries with exit code `2`.

Top-level fields:

| Field | Required | Type | Meaning |
| --- | --- | --- | --- |
| `version` | yes | integer | Must be `1`. |
| `answers` | yes | list | Explicit mid-step decision answers. May be empty. |

Each entry in `answers`:

| Field | Required | Type | Meaning |
| --- | --- | --- | --- |
| `stage` | yes | string | Exact stage ID. Wildcards and globs are forbidden. |
| `kind` | yes | string | Exact mid-step `pkg/event.GateKind`: `"input"`, `"permission"`, `"sign-in"`, or `"check"`. `"review"` is forbidden (exit `2`). |
| `round` | no | integer | If set (`>= 1`), matches only that run round. Omitting or `0` matches any round. |
| `question` | no | string | If set, must match `Decision.Question` verbatim. |
| `asks` | when `kind` is `permission` | `[]string` | Exact set of commands or tools in `Decision.Asks` (order-independent, non-empty, matched verbatim). Bare wildcard grants (`*` and `**`) are forbidden, while literal glob characters in an exact command (such as `find . -name '*.go'`) are allowed. Forbidden for other kinds. |
| `text` | for `input`, `check` | string | Answer text. For `check`, must match one of `Decision.Options`. |
| `allow` | for `permission`, `sign-in` | boolean | For `permission`, `true` to grant or `false` to deny. For `sign-in`, only `false` (skip) is accepted noninteractively; `allow: true` is rejected at decode time (exit `2`) because signing in to a user's MCP server requires a person. |

Example `answers.yaml`:

```yaml
version: 1
answers:
  - stage: implement
    kind: input
    round: 1
    question: "Which port should the health endpoint listen on?"
    text: "8080"
  - stage: implement
    kind: permission
    asks:
      - "go test ./..."
    allow: true
  - stage: implement
    kind: sign-in
    allow: false
  - stage: verify
    kind: check
    text: "retry"
```

### Matching and consumption rules

1. **Exact match only.** An entry matches a pending `engine.Decision` only if `stage`, `kind`, optional `round`, optional `question`, and (for `permission`) the exact `asks` set all match.
2. **Decode-time ambiguity check.** Before opening the engine, Go rejects with exit code `2` any two entries whose match keys (`stage`, `kind`, `round`, `question`, and for `permission` the `asks` set) could match the same decision (for example, one with `round: 0` and another with `round: 1` for the same `stage`, `kind`, and overlapping `question`). A repeated prompt needs distinct `round` or `question` values.
3. **Single use.** Once an entry answers a decision, it is consumed and cannot match another decision in the same CLI invocation.
4. **Unmatched mid-step decision.** Because mid-step decisions cannot outlive the engine ([ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md)), Go cancels the run, closes the engine, and exits `5` (`needs_input`, `awaiting: "decision"`), reporting the cancelled `Run` in `result` and the unanswered decision(s) as stored (state `"cancelled"`) in `pending`.

## The run manifest

`inkunactl run manifest [--patch FILE] RUN_ID` prints one JSON document that ties a run's result to the configuration it ran under and the patch it produced, for a benchmark or for comparing two runs ([ADR-022](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/022-run-manifest.md)). It reads the database read-only, so it works beside the desktop app. Like `inkunactl run events`, it is not a `workflow` command: it has no `--json` envelope, and it exits `0`, or `1` with the reason on stderr.

`--patch FILE` also writes the run's patch, made again from the project's repository, so it works after the run's worktree is removed. The file is written only when the patch has the hash the run recorded. Otherwise the command fails, prints no manifest, and leaves any file already at that path as it was.

The document holds facts only: IDs, names of stages, agents, runtimes, and models, versions, digests, counts, times, and codes. It never holds a title, a prompt, an answer, an error message, a branch, or a path. Every key is always present, and a measurement Inkuna does not have is `null`, never zero.

| Field | What it holds |
| --- | --- |
| `schemaVersion` | `1`. A new field, or a new value in an open set, keeps it |
| `run`, `task`, `plan` | Their IDs, the plan's `digest`, and whether a person edited it, for this run or one it reruns (`revised`), `null` when an approval was not recorded or a rerun run was deleted |
| `final`, `state` | `final` is `false` for a run that has not ended, whose figures are up to now. An ended run that is continued later has another manifest |
| `inkunaVersion`, `runtimes` | The build that ran the run last, and the version each runtime its plan uses answered with, `null` for one that did not answer |
| `configuration` | The configuration `hash` the run last took and the digest of each of its `parts`. `rounds` has each one the run took, with its Inkuna and runtime versions. Hashes compare only between runs of one Inkuna version |
| `routingPolicyVersion`, `pricingVersion` | The routing policy the plan was made with, and the pricing table that priced the calls, `null` when none or more than one did |
| `time` | `totalMs`, `elapsedMs` since the run was created, `activeMs`, and `parts`, which never overlap and add up to `totalMs`. `parts` is `null` for a run created before Inkuna recorded when it queued |
| `limited` | The limit the run stopped at, or `null` |
| `rounds` | Each round and why it started: `start`, `checks`, `changes`, `check-rerun`, or `resume` |
| `stages` | Each stage's kind, agent, runtime, model, and effort as planned, the `models` its calls used, and its `attempts`, with their outcome, error code, and times. Attempts overlap between stages, so they do not add up |
| `decisions` | What the run waited on a person for: its kind, stage, round, state, and verdict |
| `usage` | The model calls of the `run`, of its `planning`, and their `total`: tokens, cost in millionths of a US dollar, and premium requests in thousandths. A sum covers the calls that reported it, and the counts beside it (`inputUnreported`, `unpriced`, and so on) say how many it leaves out. `planning` is `null` when an earlier run from the same plan counts it |
| `patch` | The commit the run started from (`base`), its last commit (`head`) and that commit's `tree`, the patch's `sha256`, and whether the workspace had `uncommitted` changes, which are not in the patch. `null` for a run that never had a workspace |
| `record` | The benchmark's run record |

`record` uses the benchmark's names. These need no explanation beyond the fields above: `repo_sha`, `config_hash`, `runtime_version`, `model_id`, `started_at`, `duration_ms`, `status`, and `patch_hash`. `config_hash`, `runtime_version`, and `model_id` are `null` when the run had more than one. The rest:

| Field | Value |
| --- | --- |
| `input_tokens`, `cached_tokens`, `output_tokens`, `reasoning_tokens` | Fresh input and cache writes, cache reads, output, and the part of output that was reasoning, planning included. Each is `null` when any call did not report it, as Copilot does not report input |
| `cost_usd`, `cost_source` | The cost, and `reported`, `estimated`, or `mixed`. When any call has no known cost they are `null` and `unknown`. A run that made no call cost `0`, with no source |
| `retry_count` | Model calls started again, and stages run again other than to fix failed checks or requested changes |
| `approval_count` | The plan's approvals, and each review, permission, and sign-in a person decided |
| `human_minutes` | Always `null`: Inkuna knows how long the run waited (`time.parts.waitingMs`), not how long a person worked |
| `experiment_id`, `task_id`, `arm_id`, `repetition`, `seed`, `log_path` | Always `null`, for the benchmark's runner to fill in. Inkuna's own task ID is `task` |
| `acceptance_pass`, `regression_pass`, `policy_pass`, `violation_count`, `grader_version` | Always `null`, for the grader |

## Secret redaction

No declared secret of at least `shortestHiddenSecret` (`6`) bytes or credential pattern may appear in stdout or stderr under any output mode (`--json`, `--jsonl`, or default):

- **Which secrets are scrubbed.** The CLI resolves the values of the secrets declared in `inkuna.yaml` (including MCP server secrets), environment first, through `secrets.Resolver`. `inkuna.yaml` never holds secret values. A keychain read failure makes that secret unavailable and does not fail a read-only command, matching `secrets.Resolver.Environment`. The `shortestHiddenSecret` (`6`-byte) minimum from `internal/app/checklog.go` applies to every output mode (`--json`, `--jsonl`, human stdout, and stderr) so short values neither garble text nor withhold JSON results; when a declared secret is skipped for being shorter than 6 bytes, `inkunactl` writes one warning per command to stderr naming the secret (never its value).
- **Structured output (`--json` and `--jsonl`).** String values in the typed envelope or `pkg/event.Event` are redacted before encoding (literal declared secret values and `internal/runtime.Redact`), never by running regexes over encoded bytes, so the output stays valid JSON and JSON-escaped secrets (`"`, `\`, `<`, `>`, `&`) are still caught. Raw JSON fields in a payload, such as `Plan.Document`, are decoded and their string values redacted the same way before the payload is encoded again. A final byte check over the encoded output verifies that neither the raw nor the JSON-escaped form of any declared secret appears before bytes are written to stdout.
- **The final check fails closed.** If it finds a declared secret, nothing containing it is written. Under `--json`, stdout gets an envelope with `status: "failed"`, `exitCode: 1`, and `error.code: "internal"` in its place; if a declared secret collides with `"internal"`, `error.code` uses `"output_withheld"`, and if it collides with a required envelope keyword (`schemaVersion`, `command`, `status`, `exitCode`, `failed`), stdout is withheld and stderr reports the failure rather than emitting the secret. Under `--jsonl`, the event line is withheld, the stream stops there, and the CLI reports the failure on stderr and exits `1`, closing the engine as on any other internal failure.
- **Human output and stderr.** Both write through a line-buffered redacting writer modelled on `internal/app/checklog.go`: it holds back a partial match across `Write` calls and applies `internal/runtime.Redact` to each completed line.

## Invariants

- **Go is the only validator.** Flag conflicts, `--answers` strict decoding and decode-time overlap rejection, exact matching, and exit-code classification live in Go (`cmd/inkunactl`), never in shell wrappers.
- **Pending approvals never exit `0` when starting or advancing a run.** `run`, `approve` of a gate, and `resume` always exit `4` (`paused`) at an unapproved plan or a review gate. `workflow plan`, which only creates a plan, exits `0` on success.
- **One JSON object per `--json` call.** Stdout under `--json` is always one parseable `schemaVersion: 1` JSON object, even on pause, cancellation, refusal, or crash recovery failure.
- **No blanket auto-approve.** `inkunactl workflow` exposes no flag or input syntax that approves unseen plans, pre-approves review gates, signs in unattended, or grants uninspected permissions.
- **No raw secrets leave the process.** Structured output redacts string values before encoding with a final raw and JSON-escaped byte check (failing closed on collision), human stdout and stderr use a line-buffered redacting writer modelled on `internal/app/checklog.go`, and declared secrets shorter than `shortestHiddenSecret` (`6` bytes) are skipped with one stderr warning per command naming the secret.

## Related docs

- [The engine API](engine-api.md): how `inkunactl` calls `pkg/engine` (`Plan`, `Revise`, `Approve`, `Start`, `RunEvents`, `Decisions`, `Decide`, `Cancel`, `Resume`).
- [App lifecycle](lifecycle.md): data directory lock ownership and read-only commands beside the desktop.
- [Configuration](configuration.md): `inkuna.yaml`, `INKUNA_DATA_DIR`, and declared secrets.
- [ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md): foreground CLI run ownership and checkpoints.
- [ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md): approval binding to plans, policy digests, and decisions.
- [ADR-017](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/017-cli-output-exit-codes-noninteractive.md): the decision record for this contract.
