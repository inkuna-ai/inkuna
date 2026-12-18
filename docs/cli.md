---
title: CLI workflow output, exit codes, and noninteractive mode
lastUpdated: 2026-12-18
author: Brandon Manning
tags: [inkunactl, engine, cli, security]
status: draft
---

# CLI workflow output, exit codes, and noninteractive mode

`inkunactl workflow` drives Inkuna's headless engine (`pkg/engine`) from a terminal or a CI job without the desktop app. This document specifies the machine-readable output contract (`--json` and `--jsonl`), stdout and stderr separation, process exit codes, noninteractive approval inputs, and secret redaction that `cmd/inkunactl` enforces. [ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md) decides foreground run ownership and checkpoints, [ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md) decides how approvals bind to plans and decisions, and [ADR-017](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/017-cli-output-exit-codes-noninteractive.md) records the contract decisions below.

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
    cmd["inkunactl workflow ..."] --> redact["Redacting writer (literal secrets + runtime.Redact)"]
    redact --> mode{"Output mode"}
    mode -->|"--json"| jsonOut["stdout: one Result envelope"]
    mode -->|"--jsonl"| jsonlOut["stdout: pkg/event.Event lines"]
    mode -->|"default"| humanOut["stdout: human summary"]
    cmd --> diag["Progress, prompts, warnings, diagnostics"]
    diag --> redactErr["Redacting stderr writer"]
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
| `result` | no | object or array | Typed payload from `pkg/engine` (`Plan`, `Approval`, `Run`, `RunPage`, `[]Decision`) or validation result. Omitted when no object exists. |
| `awaiting` | no | string | Present when `status` is `"paused"` or `"needs_input"`. Closed set: `"plan_approval"` or `"decision"`. |
| `pending` | no | `[]engine.Decision` | Present when `awaiting` is `"decision"`: the pending decisions waiting for an answer. |
| `error` | no | object | Present on `"failed"` and `"invalid"` (and optionally on `"cancelled"` or `"timed_out"`). See [Error object](#error-object). |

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
| `usage` | Bad CLI flags, arguments, or invalid `--answers` file | `2` |
| `data_dir_in_use` | `engine.ErrDataDirInUse` | `1` |
| `closed` | `engine.ErrClosed` | `1` |
| `run_failed` | Run ended in `engine.RunFailed` | `1` |
| `run_interrupted` | Run ended in `engine.RunInterrupted` | `1` |
| `internal` | Unexpected engine, storage, or I/O failure | `1` |
| `cancelled` | Signal cancellation or `engine.RunCancelled` | `3` |
| `needs_input` | Mid-step decision had no matching noninteractive answer | `5` |
| `timed_out` | Bounded wait limit exceeded | `6` |

### Compatibility

Adding an optional field or a new `error.code` keeps `schemaVersion: 1`. Removing or renaming a field, changing a field's type or meaning, or adding a value to a closed set (`status`, `awaiting`) increments `schemaVersion`. Callers should ignore unknown fields and unknown `error.code` values.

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
    "project": "proj_01J...",
    "task": "task_01J...",
    "title": "Add health check endpoint",
    "stages": [],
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
{"schemaVersion":1,"installation":"inst_01J...","run":"run_01J...","sequence":2,"time":"2026-12-18T21:00:00.234567Z","kind":"run.started","project":"proj_01J...","task":"task_01J...","round":1}
{"schemaVersion":1,"installation":"inst_01J...","run":"run_01J...","sequence":9,"time":"2026-12-18T21:02:15.000000Z","kind":"run.waiting","project":"proj_01J...","task":"task_01J...","round":1,"gate":{"kind":"review","stage":"review","id":"dec_01J..."}}
```

`--jsonl` never interleaves summary envelopes or diagnostic strings into stdout. When the command stops (completed, paused, needs input, cancelled, timed out, or failed), the exit code reports the outcome and stderr carries any human-readable reason.

## Exit codes

Every `inkunactl workflow` command exits with one of seven cross-platform codes:

| Code | Name | `--json` `status` | Meaning |
| --- | --- | --- | --- |
| `0` | `ExitOK` | `ok` | Command succeeded, and any foreground run reached `completed`. |
| `1` | `ExitFailed` | `failed` | Execution, runtime, storage, or environment failure (`RunFailed`, `RunInterrupted`, `ErrDataDirInUse`, `ErrClosed`, unexpected I/O or engine error). |
| `2` | `ExitInvalid` | `invalid` | Validation failure, bad flags or usage, invalid `--answers` file, `*engine.Refusal` (`invalid`, `state`, `policy`, `approval`, `budget`), `ErrPlanChanged`, `ErrNotFound`, or `ErrOperationConflict`. |
| `3` | `ExitCancelled` | `cancelled` | Foreground run was cancelled by `SIGINT`, `SIGTERM`, `SIGHUP`, or ended in `RunCancelled`. |
| `4` | `ExitPaused` | `paused` | Stopped at an approval checkpoint: pending plan approval, or a review gate reached in noninteractive mode or with `--no-wait`. |
| `5` | `ExitNeedsInput` | `needs_input` | Noninteractive run stopped because a mid-step decision (`input`, `permission`, `sign-in`, `check`) had no matching explicit answer. |
| `6` | `ExitTimedOut` | `timed_out` | Bounded wait limit exceeded before the run finished. |

Note the distinction between driving a run and issuing a cancel command: `inkunactl workflow cancel RUN_ID` exits `0` (`ok`) when it successfully cancels the run, while a foreground `run`, `approve`, or `resume` whose run is cancelled exits `3` (`cancelled`).

## Noninteractive mode and explicit approvals

Noninteractive mode is active when `--non-interactive` is set or when stdin is not a terminal. In noninteractive mode:

1. **The CLI never prompts on stdin.**
2. **There is no blanket auto-approve option.** `inkunactl workflow` has no `--auto-approve`, `--yes`, or wildcard approval flag. Every approval must name what was inspected.
3. **A pending approval is never reported as success.** Reaching an unapproved plan or an unanswered review gate always exits `4` (`paused`).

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

- `workflow plan` produces a `Plan` with its `id` and canonical `digest`, without starting a run.
- `workflow approve --plan PLAN_ID --digest SHA256` calls `Engine.Approve` for that exact plan and digest ([ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md)).
- `workflow run` starts a run only when given `--approval APPROVAL_ID` or an explicit `--plan PLAN_ID --digest SHA256`.
- Calling `workflow run` noninteractively with a new task and no explicit approval plans the task and exits `4` (`paused`, `awaiting: "plan_approval"`) with the `Plan` in `result`.

### Stage decision answers (`--answers FILE`)

When a noninteractive run needs to answer mid-step decisions (or explicitly answer a known review gate), the caller passes `--answers FILE` (YAML or JSON). Go decodes the file strictly before opening the engine and rejects unknown keys, missing required fields, or invalid values with exit code `2`.

Top-level fields:

| Field | Required | Type | Meaning |
| --- | --- | --- | --- |
| `version` | yes | integer | Must be `1`. |
| `answers` | yes | list | Explicit decision answers. May be empty. |

Each entry in `answers`:

| Field | Required | Type | Meaning |
| --- | --- | --- | --- |
| `stage` | yes | string | Exact stage ID. Wildcards and globs are forbidden. |
| `kind` | yes | string | Exact `pkg/event.GateKind`: `"input"`, `"permission"`, `"sign-in"`, `"check"`, or `"review"`. |
| `round` | no | integer | If set (`>= 1`), matches only that run round. Omitting or `0` matches any round. |
| `question` | no | string | If set, must match `Decision.Question` verbatim. |
| `asks` | when `kind` is `permission` | `[]string` | Exact set of commands or tools in `Decision.Asks` (order-independent, non-empty, no wildcards). Forbidden for other kinds. |
| `text` | for `input`, `check` | string | Answer text. For `check`, must match one of `Decision.Options`. |
| `allow` | for `permission`, `sign-in` | boolean | `true` to grant/allow, `false` to deny/skip. |
| `review` | for `review` | object | Either `{"approve": true}` or `{"changes": [{"stage": "...", "text": "..."}]}` (never both). |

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
  - stage: verify
    kind: check
    text: "retry"
```

### Matching and consumption rules

1. **Exact match only.** An entry matches a pending `engine.Decision` only if `stage`, `kind`, optional `round`, optional `question`, and (for `permission`) the exact `asks` set all match.
2. **No ambiguity.** If two unused entries match the same pending decision, Go refuses the match as a validation error (exit `2`) and stops the run rather than guessing.
3. **Single use.** Once an entry answers a decision, it is consumed and cannot match another decision in the same CLI invocation. A workflow expecting the same prompt in round 1 and round 2 supplies two entries (or sets `round: 1` and `round: 2`).
4. **Unmatched review gate.** Leaves the run paused at its gate, closes the engine, and exits `4` (`paused`, `awaiting: "decision"`).
5. **Unmatched mid-step decision.** Because mid-step decisions cannot outlive the engine ([ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md)), Go cancels the run, closes the engine, and exits `5` (`needs_input`, `awaiting: "decision"`).

## Secret redaction

No raw secret may appear in stdout or stderr under any output mode (`--json`, `--jsonl`, or default):

- Every CLI output stream wraps its writer in a redactor that applies:
  1. literal replacement (`[REDACTED]`) for every non-empty value of every secret declared in the loaded configuration (`internal/secrets`);
  2. pattern-based credential redaction (`internal/runtime.Redact`) for bearer tokens, API keys, passwords, and credential key/value pairs.
- Redaction covers JSON envelopes, `error.message`, refusal reasons, echoed decision questions, progress lines, and human-readable summaries.
- `pkg/event.Event` lines under `--jsonl` already exclude free text and secrets by schema ([ADR-009](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/009-store-behind-an-interface.md)), and still pass through the literal-secret check before writing.

## Invariants

- **Go is the only validator.** Flag conflicts, `--answers` strict decoding, exact matching, ambiguity detection, and exit-code classification live in Go (`cmd/inkunactl`), never in shell wrappers.
- **Pending approvals never exit `0`.** Both plan approval pauses and review-gate pauses exit `4` (`paused`).
- **One JSON object per `--json` call.** Stdout under `--json` is always one parseable `schemaVersion: 1` JSON object, even on pause, cancellation, refusal, or crash recovery failure.
- **No blanket auto-approve.** `inkunactl workflow` exposes no flag or input syntax that approves unseen plans or uninspected permissions.
- **No raw secrets leave the process.** Both stdout and stderr pass through literal and pattern redaction before bytes are written.

## Related docs

- [The engine API](engine-api.md): how `inkunactl` calls `pkg/engine` (`Plan`, `Revise`, `Approve`, `Start`, `RunEvents`, `Decisions`, `Decide`, `Cancel`, `Resume`).
- [App lifecycle](lifecycle.md): data directory lock ownership and read-only commands beside the desktop.
- [Configuration](configuration.md): `inkuna.yaml`, `INKUNA_DATA_DIR`, and declared secrets.
- [ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md): foreground CLI run ownership and checkpoints.
- [ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md): approval binding to plans, policy digests, and decisions.
- [ADR-017](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/017-cli-output-exit-codes-noninteractive.md): the decision record for this contract.
