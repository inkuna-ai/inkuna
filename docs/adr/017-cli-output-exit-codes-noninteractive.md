---
title: "ADR-017: CLI JSON output envelope, JSONL event stream, exit codes, and noninteractive approval inputs"
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [architecture, inkunactl, engine, security]
status: current
---

# ADR-017: CLI JSON output envelope, JSONL event stream, exit codes, and noninteractive approval inputs

The issue that needs this decision: #177. It settles what [ADR-002](002-foreground-cli-runs.md#left-open) left to the CLI's output contract before `inkunactl workflow` commands are built: the exit code numbers, the JSON shape of a paused result, and how noninteractive inputs name the questions and gates they answer.

## Context

`inkunactl workflow` will plan, start, follow, approve, resume, and cancel runs in the foreground ([ADR-002](002-foreground-cli-runs.md)), from a terminal and from CI jobs, scripts, and benchmarks. Scripts and CI steps depend on three contracts that are costly to change once callers rely on them:

- **What stdout and stderr carry.** A caller piping `inkunactl workflow ... --json | jq` or reading `--jsonl` events cannot tolerate progress text, prompts, or warnings mixed into stdout, nor can it handle silent empty stdout when a command pauses or fails.
- **What process exit codes mean.** A CI job must tell a succeeded run apart from a validation or policy refusal, an execution failure, a cancellation, a run paused at a review gate (which a later step or person will approve), a noninteractive run stopped because a mid-step decision had no answer, and a bounded wait that expired. A command asked to start or advance a run must never report a pending approval as success.
- **How noninteractive mode handles approvals.** [ADR-011](011-approvals.md) binds every plan approval to the exact plan, canonical digest, policy digest, and approver, and every stage decision to its run, stage, and round. A blanket `--auto-approve` or `--yes` flag on workflows would bypass that boundary and let a CI job approve an unseen plan or grant an unexpected command permission.

What is already true, and this record keeps:

- **`pkg/engine` defines the typed payloads** (`Plan`, `Approval`, `Run`, `RunPage`, `Decision`, `*Refusal`, and sentinel errors; [ADR-010](010-engine-public-types.md), [ADR-011](011-approvals.md)).
- **`pkg/event.Event` is the versioned run event envelope** (`SchemaVersion = 1`), carrying facts only and never free text or secrets ([ADR-009](009-store-behind-an-interface.md#redaction)). `inkunactl run events` already emits raw `pkg/event.Event` JSON lines.
- **Only a review gate outlives the CLI.** Mid-step decisions (`input`, `permission`, `sign-in`, `check`) cannot outlive the engine process; in noninteractive mode, an unanswered one stops the run ([ADR-002](002-foreground-cli-runs.md#pausing-at-a-review-gate-and-reopening)).
- **File formats Inkuna reads decode strictly** and reject unknown keys.
- **No raw secrets reach logs or output** (`SECURITY.md`). Today `internal/runtime.Redact` scrubs credential patterns on runtime output, and `internal/app/checklog.go` is the precedent for scrubbing declared secret values across streaming writes; `inkunactl` itself does not yet scrub declared secret values on CLI output.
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

1. **Explicit approval inputs only.** Plans are approved by exact plan ID and digest (or started from a recorded `ApprovalID`). Review gates are answered only by `workflow approve` naming a decision ID the caller inspected. Mid-step decisions in noninteractive runs are answered only by a strictly decoded `--answers` file naming the exact stage, gate kind, and (for permissions) asks. No blanket auto-approve flag or wildcard matcher exists for normal use.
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
  - `result`: the command's `pkg/engine` payload (`Plan`, `Approval`, `Run`, `RunPage`, `[]Decision`) or validation summary, omitted when none exists. On `"needs_input"`, `result` is the `Run` in state `"cancelled"` after the CLI stopped it.
  - `awaiting`: closed set `"plan_approval"` or `"decision"`, present when `status` is `"paused"` or `"needs_input"`.
  - `pending`: `[]engine.Decision`, present when `awaiting` is `"decision"`. On `"paused"`, these decisions are in state `"pending"`. On `"needs_input"`, they are the decisions the CLI could not answer, as stored when it stopped (state `"cancelled"`, because the run was cancelled).
  - `error`: `{"code", "message", "policy?"}`, present when `status` is `"failed"`, `"invalid"`, or `"needs_input"` (code `"needs_input"`), and optionally with context on `"cancelled"` or `"timed_out"`.
  - Under `--json`, `main` does not duplicate the error on stderr; the structured `error` object on stdout is the report.
- **Compatibility rules.** Adding an optional field or a new `error.code` value keeps `schemaVersion: 1`. Removing or renaming a field, changing a field's type or meaning, or adding a value to a closed set (`status`, `awaiting`) increments `schemaVersion`.
- **`--jsonl` streams `pkg/event.Event` as is.** No wrapper object and no trailing summary line are written to stdout; the process exit code reports the outcome, and stderr carries any diagnostic message on non-zero exit.

### Exit codes

`inkunactl workflow` uses seven exit codes across every platform:

| Code | Constant | `--json` `status` | Meaning |
| --- | --- | --- | --- |
| `0` | `ExitOK` | `ok` | Command succeeded, and any foreground run reached `completed`. |
| `1` | `ExitFailed` | `failed` | Execution, runtime, storage, or environment failure (`RunFailed`, `RunInterrupted`, `ErrDataDirInUse`, `ErrClosed`, unexpected I/O or engine error). |
| `2` | `ExitInvalid` | `invalid` | Validation failure, bad flags or usage, unknown key or ambiguity in `--answers`, `*engine.Refusal` (`invalid`, `state`, `policy`, `approval`, `budget`), `ErrPlanChanged`, `ErrNotFound`, `ErrOperationConflict`, `ErrCursorExpired`. |
| `3` | `ExitCancelled` | `cancelled` | Foreground run was cancelled by signal (`SIGINT`, `SIGTERM`, or `SIGHUP` on Unix; Ctrl-C, Ctrl-Break, or console close on Windows) or ended in `cancelled`. |
| `4` | `ExitPaused` | `paused` | Stopped at an approval checkpoint: pending plan approval, or a review gate reached in noninteractive mode or with `--no-wait`. |
| `5` | `ExitNeedsInput` | `needs_input` | Noninteractive run stopped because a mid-step decision (`input`, `permission`, `sign-in`, `check`) had no matching explicit answer. |
| `6` | `ExitTimedOut` | `timed_out` | Bounded wait limit expired before the run finished. |

- **`ErrSubscriberBehind` never reaches the caller.** Streaming commands handle `ErrSubscriberBehind` internally by resubscribing from the last cursor. `ErrCursorExpired` cannot be recovered by resubscribing and maps to exit `2` (`cursor_expired`).
- **For commands asked to start or advance a run (`run`, `approve` of a gate, `resume`), a pending approval is never exit `0`.** Reaching a plan approval boundary or a review gate without an explicit approval always exits `4` (`paused`). By contrast, `workflow plan` succeeding with a plan that has not yet been approved exits `0`.
- **Existing commands outside `workflow` keep their contracts** (for example, `inkunactl docs validate` keeps `1` for invalid docs and `2` when the check cannot run).

### Noninteractive mode and explicit approval inputs

- **Activation.** Noninteractive mode is active when `--non-interactive` is passed or when stdin is not a terminal. It never prompts on stdin.
- **No blanket auto-approve.** `inkunactl workflow` provides no `--auto-approve`, `--yes`, `--approve-all`, or wildcard approval input for normal use.
- **Plan approval is explicit.** `workflow plan` plans without starting and exits `0`. `workflow approve --plan PLAN_ID --digest SHA256` records an approval of that exact plan version. `workflow run` starts only from an explicit `--approval APPROVAL_ID` (or an explicit `--plan PLAN_ID --digest SHA256` naming a plan already inspected). In noninteractive mode, `workflow run` given a new task without a plan approval plans the task and exits `4` (`paused`, `awaiting: "plan_approval"`) with the `Plan` in `result`.
- **Review gates are never pre-approved in `--answers`.** A pre-written review approval would approve changes nobody inspected ([ADR-011](011-approvals.md)), so `kind: review` in `--answers` is rejected at decode time with exit `2`. Reaching a review gate in noninteractive mode (or with `--no-wait`) leaves the run paused at the gate and exits `4` (`paused`, `awaiting: "decision"`). Reopening uses `workflow approve --run RUN_ID --decision DECISION_ID --stage STAGE --round ROUND` (with `--approve` or `--request-changes`), passing those fields through to `Engine.Decide`.
- **Mid-step decisions use `--answers FILE`.** In noninteractive mode, mid-step decisions are answered only from a strictly decoded YAML or JSON file (`version: 1`, `answers: [...]`; unknown keys fail at decode time with exit `2`):
  - Every entry names the exact `stage` ID and `kind` (`input`, `permission`, `sign-in`, or `check` — never `review`), with no wildcards or globs, plus optional `round` and `question` filters.
  - A `permission` entry must list `asks` matching the pending decision's `Asks` set verbatim; a permission grant never covers an unrequested command or tool.
  - A `sign-in` entry only accepts `allow: false` (skip) noninteractively; `allow: true` is refused at decode time (exit `2`) because signing in to a user's MCP server requires a person.
  - Each entry carries exactly the answer field for its `kind` (`text` or `allow`), mirroring `engine.DecideRequest`.
  - **Ambiguity is rejected at decode time.** Before opening the engine, Go rejects with exit `2` any two entries whose match keys (`stage`, `kind`, `round`, `question`, and for permissions the `asks` set) could match the same decision. A repeated prompt needs distinct `round` or `question` values.
  - Each entry is single-use: once it answers a decision, it is consumed and cannot match again.
  - An unmatched mid-step decision cancels the run (per [ADR-002](002-foreground-cli-runs.md#pausing-at-a-review-gate-and-reopening)), closes the engine, and exits `5` (`needs_input`) with the cancelled `Run` in `result` and the unanswered decision(s) as stored (state `"cancelled"`) in `pending`.

### Secret redaction

- **Which secrets are scrubbed.** The CLI resolves the values of every secret declared in `inkuna.yaml` (including MCP server secrets), environment first, through `secrets.Resolver`. `inkuna.yaml` holds only names, never values. A keychain read failure makes that secret unavailable and does not fail a read-only command, matching `secrets.Resolver.Environment`. Values shorter than `shortestHiddenSecret` (`6` bytes, matching `internal/app/checklog.go`) are skipped across every output mode so short values neither garble strings nor withhold JSON results; when one is skipped, `inkunactl` writes one warning per command to stderr naming the secret (never its value).
- **Structured output (`--json` and `--jsonl`).** String values inside the typed envelope or event are redacted before JSON encoding (literal declared secret values and `internal/runtime.Redact` credential patterns), never by running regexes over encoded JSON bytes, so output always stays valid JSON and JSON-escaped secrets (`"`, `\`, `<`, `>`, `&`) are still found. Raw JSON fields in a payload, such as `Plan.Document`, are decoded and their string values redacted the same way. A final check scans the encoded bytes for both the raw and the JSON-escaped form of each declared secret before writing to stdout.
- **The final check fails closed.** A declared secret found in encoded output is never written. Under `--json`, the envelope is replaced by one with `status: "failed"`, `exitCode: 1`, and `error.code: "internal"`; if a declared secret collides with `"internal"` in that fallback, `error.code` uses the open-set code `"output_withheld"`, and if it collides with a required envelope keyword (`schemaVersion`, `command`, `status`, `exitCode`, `failed`), stdout is withheld and stderr reports the failure rather than leaking the secret. Under `--jsonl`, the event line is withheld, the stream stops, and the CLI reports the failure on stderr and exits `1`.
- **Human output and stderr.** Both use a line-buffered redacting writer modelled on `internal/app/checklog.go`: it holds back bytes at the end of a `Write` that could be the prefix of a declared secret and applies `internal/runtime.Redact` to each completed line.

### Left open

| Question | Settled by |
| --- | --- |
| Exact flag names and subcommand UX for `workflow plan`, `run`, `status`, `events`, `decisions`, `approve`, `resume`, and `cancel` | the issue that adds the `inkunactl workflow` commands |
| Bounded wait flags (`--timeout`, `--wait-timeout`) | settled: [cli.md](../cli.md#time-limits) |
| `--dry-run` and configuration fingerprint fields | settled: [cli.md](../cli.md#dry-runs) |
| CI workflow examples and end-to-end contract fixtures across every subcommand | the issue that documents CI usage and guards output with contract tests |

## Consequences

**Easier:**

- **Reliable scripting and CI.** Every `--json` call returns one parseable document with an unambiguous `status` and `exitCode`, and `--jsonl` streams the exact `pkg/event.Event` contract already used by `inkunactl run events` and sinks.
- **No silent approvals.** A CI pipeline cannot accidentally approve a changed plan, pre-approve an uninspected review gate, or grant an unexpected shell command; any unhandled checkpoint stops with a distinct non-zero code (`4` or `5`), and conflicting `--answers` entries fail before any engine work starts.
- **Cross-platform parity.** Exit codes `0`–`6` behave identically on macOS, Linux, and Windows.

**Harder:**

- **Two steps for unattended plan-then-run and review gates.** A noninteractive workflow cannot plan and execute an unseen plan in one call, nor pre-approve a review gate in `--answers`; callers inspect the plan digest or review decision ID and approve it explicitly.
- **Two output paths to maintain.** Every `workflow` command must construct a typed result for `--json` (and human rendering), route all diagnostics to stderr, and never bypass the redacting writer.

**What later work must keep true, and where Go enforces it:**

| Rule | Where Go enforces it |
| --- | --- |
| Exit codes `0`–`6` map deterministically from engine outcomes, refusals, sentinels (including `ErrCursorExpired`), pauses, and cancellations, and commands starting or advancing a run never map a pending approval to `0` | exit-code classification tests in `cmd/inkunactl` |
| Every `--json` outcome (ok, paused, needs_input, cancelled, timed_out, invalid, failed) produces one valid `schemaVersion: 1` JSON object on stdout and nothing else; `--jsonl` writes only `pkg/event.Event` lines | JSON envelope, JSONL stream, and golden schema tests in `cmd/inkunactl` |
| Noninteractive `--answers` files reject unknown keys, `kind: review`, `sign-in` with `allow: true`, wildcard `stage` IDs, bare `*`/`**` permission asks (while allowing literal command arguments like `find . -name '*.go'`), overlapping/ambiguous entries at decode time, mismatched `asks`, and blanket auto-approve fields | strict decoder and matcher tests in `cmd/inkunactl` |
| No declared secret value of at least `shortestHiddenSecret` (`6`) bytes (including JSON-escaped, chunk-spanning, or raw-JSON-nested values) or credential pattern appears in stdout or stderr, shorter declared secrets warn once on stderr by name, and a secret the final check finds fails the command closed with exit `1` | redaction tests in `cmd/inkunactl` |

**Worth revisiting** if a future remote client or hosted service needs additional exit distinctions (such as authentication failure vs local validation) or if `schemaVersion` must advance for a breaking envelope change.
