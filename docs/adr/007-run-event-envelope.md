---
title: "ADR-007: Run events are a facts-only envelope in pkg/event, numbered per run"
lastUpdated: 2026-12-14
author: Brandon Manning
tags: [architecture, engine, events]
status: deprecated
---

# ADR-007: Run events are a facts-only envelope in pkg/event, numbered per run

Superseded by [ADR-009](009-store-behind-an-interface.md).

The issue that needs this decision: #80.

## Context

Several readers are about to need a run's events:

- the engine's `RunEvents` stream ([ADR-001](001-headless-engine-api.md#events));
- the CLI's `--jsonl` output;
- the benchmark's run records;
- the extension sinks, later.

ADR-001 leaves the payload of a run event to this record, and the engine publishes none until it exists. Each reader parses what it gets and keeps it, so the format is a public contract.

What is stored today was not designed to be published:

- **Events belong to an attempt, not a run.** A row in `events` names a step run: one attempt at one stage, in one round. Its `sequence` counts within that attempt, so no single number orders a run's timeline.
- **Events carry content.** `domain.RunEvent` has a free-form `payload` from the runtime's own event, and a `summary` that can hold what the worker wrote. Both are redacted of known secrets, but they hold transcripts, tool arguments and output, and file content. The view shows them, and that is what they are for.
- **Nothing is stored for the run itself.** Created, started, paused at a gate, decided, cancelled, resumed, and finished are state changes on `executions`, not events, so a stream of a run's events would not say what happened to the run.
- **Planning stores events under a planning call's ID**, not a run's (`internal/planner`).

Some things must stay true:

- **No secrets or transcripts leave.** `SECURITY.md` counts a secret reaching a log or a file Inkuna writes as a vulnerability, and the audit `run.event` that sinks receive already carries no content (`pkg/extension.AuditEvent`).
- **History is not rewritten.** A migration may add to a row, never change what it said.
- **The view keeps working.** The timeline reads `domain.RunEvent` with its content, and the usage CSV and cost exports read the `usage` table.

## Options

**1. Publish what is stored.** Each stored event, as it is, with the run ID added.

- No new code.
- It publishes transcripts and tool output to every reader, and the runtime's payload changes whenever a provider's CLI does.

**2. Store a new format.** Write events in the published form, and rewrite existing rows into it.

- What is stored is exactly what is published.
- It rewrites history. Every reader of today's rows changes with it, the view included, and the content the view needs has to be kept somewhere else.

**3. Build the published form when it is read.** Stored events stay as they are. The envelope is a projection of a stored event plus the run, stage, attempt, and round it belongs to. Content stays local.

- History stays as it was, and the view does not change.
- A projection must be deterministic: the same rows always give the same envelope. A golden fixture has to guard it.
- Facts that cannot be derived, such as a run-wide order, still need storing.

## Decision

**Option 3.** A run event is published as a facts-only envelope, built from what is stored when it is read, and numbered across the whole run.

### The envelope

`pkg/event` holds the envelope's Go types and kinds. It is a leaf: it imports nothing else from Inkuna, so `pkg/engine`, the CLI, the benchmark, and `pkg/extension` can all import it.

An event is a JSON object. This is version 1:

| Field | Type | Present | What it is |
| --- | --- | --- | --- |
| `schemaVersion` | integer | always | `1` |
| `installation` | string | always | the data directory's installation ID, as `UsageRecord` carries it. With `run` and `sequence`, it names the event uniquely across machines. |
| `run` | string | always | the run (an `executions` row) |
| `sequence` | integer | always | the event's place in the run, from 1 ([Sequence](#sequence)) |
| `time` | string | always | when it happened, RFC 3339 in UTC with nanoseconds |
| `kind` | string | always | what happened ([Kinds](#kinds)) |
| `project` | string | always | the run's project |
| `task` | string | always | the run's task |
| `round` | integer | always | the run's round, from 1. A request for changes starts the next. |
| `stage` | string | for stage events | the stage's ID in the plan |
| `attempt` | string | for stage events | the attempt's ID (a step run). A stage tried again in the same round has a new one. |
| `attemptNumber` | integer | for stage events | which try at the stage this is in its round, from 1 |
| `attemptSequence` | integer | for stage events | the event's number within its attempt: the stored `sequence` |
| `parent` | integer | when there is one | the `sequence` of the event this one follows from ([Parents](#parents)) |
| `runtime` | string | for stage events | the runtime that ran the attempt, such as `claude` |
| `model` | string | when known | the model the runtime reported using |
| `outcome` | string | on `*.finished` | `succeeded`, `failed`, `cancelled`, or `interrupted` |
| `durationMs` | integer | on `*.finished` | milliseconds from the matching start to this event |
| `error` | object | on failures and warnings | `{"code": "..."}`, a code from a closed set Inkuna defines. Never the message. |
| `usage` | object | on `stage.usage` and `stage.finished` | token counts and cost ([Units](#units)) |
| `refs` | object | when there are any | references, never content ([Refs](#refs)) |
| `gate` | object | on `run.waiting` and `run.decided` | what the run waits on ([Run events](#run-events)) |
| `tracker` | object | on `tracker.write` | `tracker`, `action`, `issue`, and `outcome`, as the audit `tracker.write` carries them |
| `correlation` | object | when there are any | IDs that tie the event to other records ([Correlation](#correlation)) |

**Absent means not applicable.** An optional field is left out, never `null` or empty. A reader treats a missing field as "does not apply", and never as zero. A field marked "always" is always present, even when it is `0`.

### Kinds

A kind is `scope.what`. The scope says what the event is about: the run, a stage's attempt, or an outside system. A reader accepts a kind it does not know, and skips it or shows it by its kind alone. Adding a kind does not change the version.

| Kind | Built from |
| --- | --- |
| `run.created`, `run.started`, `run.waiting`, `run.decided`, `run.resumed`, `run.cancelling`, `run.finished` | run-level events, stored from now on |
| `stage.started` | a stored `lifecycle` event that starts an attempt |
| `stage.message` | a stored `message` event. Only that a message was sent: no text, no length. |
| `stage.tool` | a stored `tool` event: the tool's name, and in `refs` the paths it read |
| `stage.file` | a stored `file-change` event: in `refs`, the paths it changed |
| `stage.usage` | a stored `usage` event: the counts it reported |
| `stage.warning` | a stored `warning` event: an error code |
| `stage.error` | a stored `error` event that did not end the attempt: an error code |
| `stage.finished` | the attempt's end: a stored `completion` or final `error` event, with the attempt's outcome |
| `tracker.write` | a stored event that reports a tracker write |
| `stage.other` | a stored event of a kind this version does not map. Its kind alone, so nothing is lost and nothing leaks. |

### Run events

From now on, the engine stores an event at each of a run's transitions, in the run's sequence:

- **`run.created`:** a plan was approved and the run recorded.
- **`run.started`:** the run began, or a round began.
- **`run.waiting`:** the run is paused. `gate.kind` says on what: `review`, `input`, `permission`, or `check`. `gate.stage` names the stage, and `gate.id` the decision's ID.
- **`run.decided`:** a person answered a gate. `gate` names it again, and `gate.verdict` is `approved`, `changes-requested`, `answered`, `granted`, or `refused`. The answer's text, a person's feedback, and an input's answer are content, and are never in the envelope.
- **`run.resumed`:** an interrupted or stopped run was started again.
- **`run.cancelling`:** someone asked to cancel the run.
- **`run.finished`:** the run reached an end, with its `outcome`.

Runs that ended before this have only their stage events. Nothing is made up for them.

### Sequence

**`sequence` numbers every event of a run, from 1, across every stage, attempt, and round.**

- It only increases, and an event's number never changes.
- A reader must not assume there are no gaps.
- `RunEvents`' cursor is this number ([ADR-001](001-headless-engine-api.md#events)), so one cursor resumes a run's stream.
- It is stored with each event, because nothing else orders events from attempts that ran side by side.
- A migration numbers existing events in the order they were stored, run by run.
- The number within an attempt stays, as `attemptSequence`.

### Parents

`parent` is the `sequence` of the event this one follows from, in the same run:

- a stage event's parent is its attempt's `stage.started`;
- `stage.started`'s parent is the `run.started` or `run.resumed` of its round;
- `run.decided`'s parent is the `run.waiting` it answers.

Events stored before run-level events existed have no `run.started` to point at, so their `stage.started` has no parent.

### Refs

`refs` holds references a reader can follow on this machine, or match against another record. It never holds what they point at:

- `artifacts`: the digests of artifacts the event produced or read;
- `paths`: files a tool read or changed, relative to the run's working directory, with `/` as the separator. A path outside it, or an absolute one, is left out, because it can name a person's home directory or another project.

### Units

- **Times** are RFC 3339 in UTC, with nanoseconds.
- **Durations** are whole milliseconds, in fields ending `Ms`.
- **Tokens** are counts: `inputTokens`, `cacheWriteTokens`, `cacheReadTokens`, and `outputTokens`. `turns` counts the model's turns.
- **Cost** is `costMicros`, whole millionths of a US dollar, so it adds up without rounding. `costSource` is `reported`, when the runtime reported it, or `estimated`, when Inkuna priced the tokens. `premiumRequests` carries a runtime's own unit where it bills in one. How cost is reserved, and what to do when usage is unknown, is ADR-005's.

### Correlation

`correlation` holds the IDs that tie an event to other records. Each one is present only when it exists:

- `operation`: the operation ID of the request that caused a run event ([ADR-001](001-headless-engine-api.md#retries-and-operation-ids));
- `a2aTask` and `a2aContext`: the A2A task and context the event belongs to;
- `call`: the model call, which a `UsageRecord` for the same call carries too.

### Redaction

**The envelope is facts only.** Redaction does not depend on finding secrets, because no field can carry free text from a run:

- **Never carried:** message text, a prompt, tool arguments or output, file content, an error's message, a person's feedback or answer, and a secret value.
- **Carried:**
  - IDs that Inkuna made;
  - names from the configuration and the plan: stages, agents, runtimes, and tools;
  - the model's name, codes from closed sets, counts, times, digests, and relative paths.

The content stays where it is today, in the store on the machine that ran the work. The engine serves it to a local caller through a call of its own, which the engine's public types name. A golden fixture fails when a field is added that could carry text.

### Delivery

The envelope follows ADR-001's stream rules: stored first and then sent live with no gap and no repeat, a bounded buffer per subscriber, and an error rather than an empty stream for an expired cursor. In addition:

- **Deterministic.** The same stored rows always give the same envelope at the same `schemaVersion`. A reader that reads an event twice gets the same bytes.
- **Immutable.** A stored event is never changed. A later fact is a later event.
- **Order within a run only.** There is no order between runs.
- **Kept as long as the run's history.** Deleting a run deletes its events. A cursor into a deleted run gets `ErrNotFound`.

### Versions

- **Not a change of version:** adding a kind, an optional field, or a value to an open set. A reader ignores what it does not know.
- **A new `schemaVersion`:** removing or renaming a field, changing a field's type, unit, or meaning, making an optional field always present, and adding a value to a closed set (`outcome`, `gate.kind`, `gate.verdict`, `error.code`).
- **Old versions stay readable.** The engine serves the newest version. A request may name an older one it still builds, and it refuses one it does not know ([ADR-001](001-headless-engine-api.md#compatibility)).

### Left open

| Question | Settled by |
| --- | --- |
| Whether sinks receive the envelope. The audit `run.event` is unchanged until then. | the issue that defines how sinks receive events |
| Events of planning, which belong to a task before there is a run | a later kind under a `plan` scope, when a reader needs them |
| The call that serves a run's content to a local caller | the issue that defines the engine's public types |
| The error codes' closed set | the issue that builds the envelope (#81) |
| How cost is reserved, and what unknown usage means | ADR-005 |
| How the envelope maps to OpenTelemetry | the issue that offers OpenTelemetry export |

## Consequences

**Easier:**

- Every reader parses one format, which can be handed to a sink, a benchmark, or another machine without leaking a transcript.
- A run's stream is resumed from one number.
- What happened to a run is in its stream, not only in its state.

**Harder:**

- **Every stored kind needs a mapping.** A kind added to `domain.RunEvent` is published as `stage.other` until its mapping is written.
- **Run transitions are now writes.** Each transition stores an event alongside the state it changes, and both must commit together.
- **Readers outside this machine see no content.** A reader that wants to show what a worker said has to be local.

**What later work must keep true, and where Go enforces it:**

| Rule | Where Go enforces it |
| --- | --- |
| `pkg/event` imports nothing else from Inkuna | a dependency test in `pkg/event` |
| The envelope carries no free text | the golden fixture in `pkg/event`, and a test that every string field is an ID, a name, a code, a digest, or a relative path |
| The same rows give the same envelope | the golden fixture, built from stored rows |
| Every stored kind maps to a kind | a test over `domain.EventKind`'s values |
| A run's sequence only increases | a storage test across attempts that run side by side |
| A run transition and its event commit together | a storage test that a failed write keeps neither |

Revisit this if a reader outside the machine needs content. That reader would get its own, separately authorized call, never a wider envelope.
