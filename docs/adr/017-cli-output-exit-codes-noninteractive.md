---
title: "ADR-017: CLI JSON output envelope, JSONL event stream, exit codes, and noninteractive approval inputs"
lastUpdated: 2026-12-18
author: Brandon Manning
tags: [architecture, inkunactl, engine, security]
status: current
---

# ADR-017: CLI JSON output envelope, JSONL event stream, exit codes, and noninteractive approval inputs

The issue that needs this decision: #177. It settles what [ADR-002](002-foreground-cli-runs.md#left-open) left to the CLI's output contract before `inkunactl workflow` commands are built: the exit code numbers, the JSON shape of a paused result, and how noninteractive inputs name the questions and gates they answer.

## Context

`inkunactl workflow` will plan, start, follow, approve, resume, and cancel runs in the foreground ([ADR-002](002-foreground-cli-runs.md)), from a terminal and from CI jobs, scripts, and benchmarks. Scripts and CI steps depend on three contracts that are costly to change once callers rely on them:

- **What stdout and stderr carry.** A caller piping `inkunactl workflow ... --json | jq` or reading `--jsonl` events cannot tolerate progress text, prompts, or warnings mixed into stdout, nor can it handle silent empty stdout when a command pauses or fails.
- **What process exit codes mean.** A CI job must tell a succeeded run apart from a validation or policy refusal, an execution failure, a cancellation, a run paused at a review gate (which a later step or person will approve), a noninteractive run stopped because a mid-step decision had no answer, and a bounded wait that expired. A pending approval must never look like success.
- **How noninteractive mode handles approvals.** [ADR-011](011-approvals.md) binds every plan approval to the exact plan, canonical digest, policy digest, and approver, and every stage decision to its run, stage, and round. A blanket `--auto-approve` or `--yes` flag on workflows would bypass that boundary and let a CI job approve an unseen plan or grant an unexpected command permission.

What is already true, and this record keeps:

- **`pkg/engine` defines the typed payloads** (`Plan`, `Approval`, `Run`, `RunPage`, `Decision`, `*Refusal`, and sentinel errors; [ADR-010](010-engine-public-types.md), [ADR-011](011-approvals.md)).
- **`pkg/event.Event` is the versioned run event envelope** (`SchemaVersion = 1`), carrying facts only and never free text or secrets ([ADR-009](009-store-behind-an-interface.md#redaction)). `inkunactl run events` already emits raw `pkg/event.Event` JSON lines.
- **Only a review gate outlives the CLI.** Mid-step decisions (`input`, `permission`, `sign-in`, `check`) cannot outlive the engine process; in noninteractive mode, an unanswered one stops the run ([ADR-002](002-foreground-cli-runs.md#pausing-at-a-review-gate-and-reopening)).
- **File formats Inkuna reads decode strictly** and reject unknown keys.
- **No raw secrets reach logs or output** (`SECURITY.md`), using `internal/runtime.Redact` and the declared secret values resolved by `internal/secrets`.
- **Inkuna runs on macOS, Linux, and Windows.** Exit codes must mean the same thing on every platform and stay below shell signal ranges.

## Options

**For `--json` and `--jsonl`:**

1. **Versioned envelope for `--json`, raw `pkg/event.Event` lines for `--jsonl`.** Every `--json` invocation writes one `schemaVersion: 1` object to stdout (`command`, `status`, `exitCode`, plus `result`, `awaiting`, `pending`, or `error`), even when paused or failed. `--jsonl` streams raw `pkg/event.Event` lines to stdout, matching `inkunactl run events` and [engine-api.md](../engine-api.md#the-cli). The two flags are mutually exclusive.
2. **Raw `pkg/engine` objects for `--json` on success, error object on failure.** Smaller on the happy path, but paused and needs-input outcomes have no single place to pair a `Run` with its pending `Decision` list or distinguish a pending plan approval from a finished `Plan` call without callers sniffing fields.
3. **Tagged records for `--jsonl`** (`{"type":"event","event":...}` ending in `{"type":"result",...}`). Lets one stream carry both events and a final summary, but wraps `pkg/event.Event` in a second envelope that diverges from `inkunactl run events` and from what benchmark and telemetry sinks already read.

**For exit codes:**

1. **Sequential small integers (`0`–`6`).** `0` ok, `1` execution failure, `2` validation/refusal, `3` cancelled, `4` paused, `5` input required, `6` wait timed out. Cross-platform (identical on Windows and Unix), avoids shell signal codes (`126`–`255`), and keeps every state ADR-002 names distinct.
2. **POSIX / signal-offset codes** (`10` paused, `11` input required, `124` timeout, `130` cancelled). Familiar to Unix scripts for SIGINT, but `130` conflates a signal kill with an engine-level `RunCancelled` and has no meaning on Windows.

**For noninteractive approvals:**

1. **Explicit approval inputs only.** Plans are approved by exact plan ID and digest (or started from a recorded `ApprovalID`). Stage decisions in noninteractive runs are answered only by a strictly decoded `--answers` file naming the exact stage, gate kind, and (for permissions) asks. No blanket auto-approve flag or wildcard matcher exists for normal use.
2. **Opt-in `--auto-approve` for CI.** Convenient for demos, but breaks ADR-011's guarantee that an approval covers only what was inspected and turns a prompt-injected or changed plan into an unattended execution.

## Decision

**Option 1 for all three:** a versioned single-result envelope for `--json`, raw `pkg/event.Event` lines for `--jsonl`, sequential exit codes `0`–`6`, and explicit-only approval inputs in noninteractive mode.

[cli.md](../cli.md) documents the complete schemas, examples, and matching rules that follow from this record.

### Output modes and stream separation

- **Stdout carries only results; stderr carries everything else.** Under `--json`, stdout receives exactly one JSON object and nothing else. Under `--jsonl`, stdout receives only `pkg/event.Event` JSON lines, flushed one per line. Progress messages, interactive prompts, warnings, resume hints, and non-JSON error diagnostics go to stderr.
- **`--json` and `--jsonl` are mutually exclusive.** Passing both is rejected with exit code `2`. Commands that do not stream run events (`plan`, `status`, `decisions`, `validate`) reject `--jsonl` with exit code `2`.
- **The `--json` envelope is versioned (`schemaVersion: 1`).** Every `--json` invocation writes one object with:
  - `schemaVersion`: `1` (integer, always present).
  - `command`: canonical command name such as `"workflow run"` (string, always present).
  - `status`: closed set: `"ok"`, `"failed"`, `"invalid"`, `"cancelled"`, `"paused"`, `"needs_input"`, `"timed_out"` (always present).
  - `exitCode`: integer `0`–`6`, matching `status` one-to-one (always present).
  - `result`: the command's `pkg/engine` payload (`Plan`, `Approval`, `Run`, `RunPage`, `[]Decision`) or validation summary, omitted when none exists.
  - `awaiting`: closed set `"plan_approval"` or `"decision"`, present when `status` is `"paused"` or `"needs_input"`.
  - `pending`: `[]engine.Decision`, present when `awaiting` is `"decision"`.
  - `error`: `{"code", "message", "policy?"}`, present when `status` is `"failed"` or `"invalid"` (and optionally with context on `"cancelled"` or `"timed_out"`).
  - Under `--json`, `main` does not duplicate the error on stderr; the structured `error` object on stdout is the report.
- **Compatibility rules.** Adding an optional field or a new `error.code` value keeps `schemaVersion: 1`. Removing or renaming a field, changing a field's type or meaning, or adding a value to a closed set (`status`, `awaiting`) increments `schemaVersion`.
- **`--jsonl` streams `pkg/event.Event` as is.** No wrapper object and no trailing summary line are written to stdout; the process exit code reports the outcome, and stderr carries any diagnostic message on non-zero exit.

### Exit codes

`inkunactl workflow` uses seven exit codes across every platform:

| Code | Constant | `--json` `status` | Meaning |
| --- | --- | --- | --- |
| `0` | `ExitOK` | `ok` | Command succeeded, and any foreground run reached `completed`. |
| `1` | `ExitFailed` | `failed` | Execution, runtime, storage, or environment failure (`RunFailed`, `RunInterrupted`, `ErrDataDirInUse`, `ErrClosed`, unexpected I/O or engine error). |
| `2` | `ExitInvalid` | `invalid` | Validation failure, bad flags or usage, unknown key in input, `*engine.Refusal` (`invalid`, `state`, `policy`, `approval`, `budget`), `ErrPlanChanged`, `ErrNotFound`, `ErrOperationConflict`. |
| `3` | `ExitCancelled` | `cancelled` | Foreground run was cancelled by signal (`SIGINT`, `SIGTERM`, `SIGHUP`) or ended in `cancelled`. |
| `4` | `ExitPaused` | `paused` | Stopped at an approval checkpoint: pending plan approval, or a review gate reached in noninteractive mode or with `--no-wait`. |
| `5` | `ExitNeedsInput` | `needs_input` | Noninteractive run stopped because a mid-step decision (`input`, `permission`, `sign-in`, `check`) had no matching explicit answer. |
| `6` | `ExitTimedOut` | `timed_out` | Bounded wait limit expired before the run finished. |

- **A pending approval is never exit `0`.** Reaching a plan approval boundary or a review gate without an explicit approval always exits `4` (`paused`).
- **Existing commands outside `workflow` keep their contracts** (for example, `inkunactl docs validate` keeps `1` for invalid docs and `2` when the check cannot run).

### Noninteractive mode and explicit approval inputs

- **Activation.** Noninteractive mode is active when `--non-interactive` is passed or when stdin is not a terminal. It never prompts on stdin.
- **No blanket auto-approve.** `inkunactl workflow` provides no `--auto-approve`, `--yes`, `--approve-all`, or wildcard approval input for normal use.
- **Plan approval is explicit.** `workflow plan` plans without starting. `workflow approve --plan PLAN_ID --digest SHA256` records an approval of that exact plan version. `workflow run` starts only from an explicit `--approval APPROVAL_ID` (or an explicit `--plan PLAN_ID --digest SHA256` naming a plan already inspected). In noninteractive mode, `workflow run` given a new task without a plan approval plans the task and exits `4` (`paused`, `awaiting: "plan_approval"`) with the `Plan` in `result`.
- **Stage decisions use `--answers FILE`.** In noninteractive mode, mid-step decisions (and, when explicitly provided, review gates) are answered only from a strictly decoded YAML or JSON file (`version: 1`, `answers: [...]`; unknown keys fail up front with exit `2`):
  - Every entry names the exact `stage` ID and `kind` (`input`, `permission`, `sign-in`, `check`, `review`), with no wildcards or globs, plus optional `round` and `question` filters.
  - A `permission` entry must list `asks` matching the pending decision's `Asks` set verbatim; a permission grant never covers an unrequested command or tool.
  - Each entry carries exactly the answer field for its `kind` (`text`, `allow`, or `review`), mirroring `engine.DecideRequest`.
  - Matching is unambiguous and single-use: two entries matching the same pending decision fail validation (exit `2`), and each entry answers at most one decision occurrence.
  - An unmatched review gate leaves the run paused at the gate and exits `4` (`paused`). An unmatched mid-step decision cancels the run (per [ADR-002](002-foreground-cli-runs.md#pausing-at-a-review-gate-and-reopening)) and exits `5` (`needs_input`).
- **Reopening a paused review gate** (`workflow approve`) names the pending decision explicitly (`--run`, `--decision`, `--stage`, `--round`, and `--approve` or `--request-changes`), passing those fields through to `Engine.Decide`.

### Secret redaction

- **Every byte written by `inkunactl workflow` to stdout or stderr is redacted.** Both layers run before output leaves the process:
  1. literal replacement with `[REDACTED]` of every non-empty secret value resolved from declared secrets (`internal/secrets`) and loaded configuration;
  2. pattern-based credential scrubbing via `internal/runtime.Redact`.
- **Errors, refusal reasons, prompts, and JSON fields all pass through redaction.** `pkg/event.Event` already carries no free text or secrets; `--jsonl` still verifies no raw secret value is emitted.

### Left open

| Question | Settled by |
| --- | --- |
| Exact flag names and subcommand UX for `workflow plan`, `run`, `status`, `events`, `decisions`, `approve`, `resume`, and `cancel` | the issue that adds the `inkunactl workflow` commands (INK-60) |
| Bounded wait flags (`--timeout`, `--wait-timeout`), `--dry-run`, and configuration fingerprint fields | the issue that adds dry-run planning, bounded waits, and Ctrl-C handling (INK-71) |
| CI workflow examples and end-to-end contract fixtures across every subcommand | the issue that documents CI usage and guards output with contract tests (INK-72) |

## Consequences

**Easier:**

- **Reliable scripting and CI.** Every `--json` call returns one parseable document with an unambiguous `status` and `exitCode`, and `--jsonl` streams the exact `pkg/event.Event` contract already used by `inkunactl run events` and sinks.
- **No silent approvals.** A CI pipeline cannot accidentally approve a changed plan or grant an unexpected shell command; any unhandled checkpoint stops with a distinct non-zero code (`4` or `5`).
- **Cross-platform parity.** Exit codes `0`–`6` behave identically on macOS, Linux, and Windows.

**Harder:**

- **Two steps for unattended plan-then-run.** A noninteractive workflow cannot plan and immediately execute an unseen plan in one call; callers either approve an inspected plan digest or start from an existing `ApprovalID`.
- **Two output paths to maintain.** Every `workflow` command must construct a typed result for `--json` (and human rendering), route all diagnostics to stderr, and never bypass the redacting writer.

**What later work must keep true, and where Go enforces it:**

| Rule | Where Go enforces it |
| --- | --- |
| Exit codes `0`–`6` map deterministically from engine outcomes, refusals, sentinels, pauses, and cancellations, and a pending approval never maps to `0` | exit-code classification tests in `cmd/inkunactl` |
| Every `--json` outcome (ok, paused, needs_input, cancelled, timed_out, invalid, failed) produces one valid `schemaVersion: 1` JSON object on stdout and nothing else; `--jsonl` writes only `pkg/event.Event` lines | JSON envelope, JSONL stream, and golden schema tests in `cmd/inkunactl` |
| Noninteractive `--answers` files reject unknown keys, wildcards, ambiguous matches, mismatched `asks`, and blanket auto-approve fields | strict decoder and matcher tests in `cmd/inkunactl` |
| No declared secret value or credential pattern appears in stdout or stderr (JSON, JSONL, errors, or human text) | redaction tests in `cmd/inkunactl` |

**Worth revisiting** if a future remote client or hosted service needs additional exit distinctions (such as authentication failure vs local validation) or if `schemaVersion` must advance for a breaking envelope change.
