---
title: "ADR-009: The store sits behind an interface, and the run event log is its first part"
lastUpdated: 2026-12-19
author: Brandon Manning
tags: [architecture, engine, storage, events]
status: current
---

# ADR-009: The store sits behind an interface, and the run event log is its first part

The issue that needs this decision: #83. It supersedes [ADR-007](007-run-event-envelope.md), and replaces the Storage section of [ADR-001](001-headless-engine-api.md#storage).

Corrected in place in #96, with no decision changed. A stage's `completion` or `error` does not end its attempt: `stage.finished` is logged once, when the attempt's final state is stored, and a completion is `stage.result`. The kinds and fields below say so.

## Context

Two accepted records assume that an engine keeps its state in SQLite on the machine that runs the work:

- **ADR-001** keeps the store out of the extension points and lets only records leave, through the sinks. Whether the store becomes pluggable is left to its own record.
- **ADR-007** builds the run event envelope from the stored events when it is read, so history is never rewritten.

An organization may want its engines' state in a database that it runs, backs up, and governs: one it can audit, retain, and control access to by its own rules, rather than a file on each person's machine. That database would be the real store, not a copy fed from SQLite. Not every part of that is planned yet. But the run event log is about to be built, and a log that only works as a projection over SQLite's rows would have to be redone for any other store.

What the store looks like today:

- **One concrete type.** `internal/app` holds a `*storage.Store` and calls about 140 of its methods.
- **SQLite's SQL.** It uses `strftime`, `json_each` and `json_extract`, `rowid`, pragmas, immediate transactions, and a migration history of its own ([extensions.md](../extensions.md#storage)).
- **Machine-local state.** Some of what it holds only means something on the machine that made it: worktrees, CLI sessions, runs in flight, viewed markers.
- **One owner.** The data directory lock makes one engine the owner of `inkuna.db` ([lifecycle.md](../lifecycle.md#storage-ownership)).

Some things must stay true:

- **SQLite stays the default.** A person's desktop needs no server.
- **`pkg/` names no `internal/` type** (`pkg/inkuna/publicapi_test.go`).
- **Credentials stay out of the data.** A secret lives in the keychain, the environment, or a registered `SecretStore`, never in `inkuna.yaml` or the store.
- **No transcript leaves in the envelope.** ADR-007's facts-only rule stands.

## Options

**1. Keep SQLite as the only store, and copy out.** The event log stays a projection, as ADR-007 decided, and another database receives a copy through the outbox.

- Nothing changes in the store.
- The other database is never the real store. An organization governs a copy, and the machine's file stays the source of truth.

**2. A public storage extension point now.** The store's interface goes in `pkg/`, and a module that embeds Inkuna registers its backend.

- A backend can live outside this repository.
- Every type the store takes or returns becomes public, versioned API before the interface has been tried. A change to any of them is a breaking release.

**3. An internal interface, with backends built into Inkuna, starting with the event log.** The engine depends on interfaces. SQLite implements them, and `inkuna.yaml` chooses the backend. The run event log is the first part written this way. A public point can follow once the interface has settled.

- Nothing becomes public now, and every backend is tested here against the same contract.
- Every build of Inkuna carries every backend.
- The rest of the store moves behind the interface over time, which is work spread across later changes.

## Decision

**Option 3.** The store sits behind an internal interface that the engine depends on. SQLite is the default backend, and another database may be the real store. The run event log is the first part built to it.

### The store

- **The engine depends on interfaces, not on `*storage.Store`.** They are defined in `internal/storage`, one for each area of the store, starting with the event log. An area moves behind its interface when a change touches it, or when a second backend needs it.
- **Backends are built into Inkuna.** Each lives in its own package under `internal/storage`. SQLite's is the first.
- **The configuration chooses one.** A `store` section in `inkuna.yaml` names the backend and how to reach it. Without the section, the backend is SQLite in the data directory, as today. The section decodes strictly, like every format Inkuna reads.
- **A connection's credentials come from the secret store**, by a name the section declares, as `inkuna.yaml` declares any other secret. They are never in the file.
- **Each backend has its own migrations.** The interface is the contract, not the SQL. Each backend writes its own SQL, in its own dialect.
- **Every backend passes the same contract tests.** A suite in `internal/storage` takes a constructor and checks what the interface promises. SQLite runs it in `task test`, and any later backend runs it too.
- **The interfaces avoid SQLite and the machine where they can.**
  - They take and return Go values: `time.Time`, IDs, and typed structs, never SQL, a row ID, or a JSON column.
  - A value that only means something on one machine, such as a worktree path or a CLI session, is named for what it is, so a later record can decide where it lives.
- **A public point may follow.** Once the interface has settled, a later record may put it in `pkg/` so another module can register a backend. Until then, nothing about the store is public, and `Engine` still exposes no storage type ([ADR-001](001-headless-engine-api.md#storage)).

### The run event log

The run event log is the first area behind the interface. It is where the envelope's facts live.

- **Facts are written when an event is appended, not projected when read.** Appending an event writes two things in one transaction:
  - the event as the view needs it, with its content, as today;
  - its facts in the log, in the envelope's form ([The envelope](#the-envelope)).
- **A run's transitions are written through the same interface.** The engine writes a run's new state and that transition's run event in one transaction. A backend cannot store one without the other.
- **A per-run counter numbers the run's events.** The counter sits on the run's row, and is incremented in the transaction that appends the event. This works the same in every database with transactions: no row ID, no `MAX()+1` race, no database sequence shared between runs.
- **The log's columns are typed.** Each fact the envelope carries is a column. References are rows in a table of their own, since one event can have several. Nothing is a JSON document the database has to look inside.
- **The view keeps its events.** The timeline still reads the events with their content. The usage CSV and the cost exports still read usage. The audit `run.event` is unchanged.

#### Backfill

- **Events stored before the log existed are written into it once**, when the store is opened, by Go, not SQL. Go maps each one to its envelope kind and numbers them run by run in the order they were stored.
- **Their original rows are never changed.**
- **What cannot be known is left out.** No run-level events are made up for older runs, and an error stored without a code gets the code `unknown`.

### The envelope

The envelope is ADR-007's, unchanged except that its facts are written when an event is appended. It is restated here so that this record stands alone.

#### The envelope

`pkg/event` holds the envelope's Go types and kinds, as ADR-007 decided. It is a leaf: it imports nothing else from Inkuna, so `pkg/engine`, the CLI, the benchmark, and `pkg/extension` can all import it.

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
| `attemptSequence` | integer | for stage events | the event's number within its attempt, as the attempt's own timeline numbers it |
| `parent` | integer | when there is one | the `sequence` of the event this one follows from ([Parents](#parents)) |
| `runtime` | string | for stage events | the runtime that ran the attempt, such as `claude` |
| `model` | string | when known | the model the runtime reported using |
| `outcome` | string | on `*.finished` | `succeeded`, `failed`, `cancelled`, or `interrupted` |
| `durationMs` | integer | on `*.finished` | milliseconds from the matching start to this event |
| `error` | object | on failures and warnings | `{"code": "..."}`, a code from a closed set Inkuna defines. Never the message. |
| `tool` | string | on `stage.tool` and `stage.file`, when known | the name of the tool the runtime reported |
| `usage` | object | on `stage.usage` | token counts and cost ([Units](#units)) |
| `refs` | object | when there are any | references, never content ([Refs](#refs)) |
| `gate` | object | on `run.waiting` and `run.decided` | what the run waits on ([Run events](#run-events)) |
| `tracker` | object | on `tracker.write` | `tracker`, `action`, `issue`, and `outcome`, as the audit `tracker.write` carries them |
| `correlation` | object | when there are any | IDs that tie the event to other records ([Correlation](#correlation)) |

**Absent means not applicable.** An optional field is left out, never `null` or empty. A reader treats a missing field as "does not apply", and never as zero. A field marked "always" is always present, even when it is `0`.

#### Kinds

A kind is `scope.what`. The scope says what the event is about: the run, a stage's attempt, or an outside system. A reader accepts a kind it does not know, and skips it or shows it by its kind alone. Adding a kind does not change the version.

| Kind | Appended for |
| --- | --- |
| `run.created`, `run.started`, `run.waiting`, `run.decided`, `run.resumed`, `run.cancelling`, `run.finished` | a run's transitions ([Run events](#run-events)) |
| `stage.started` | the `lifecycle` event that starts an attempt |
| `stage.message` | a `message` event. Only that a message was sent: no text, no length. |
| `stage.tool` | a `tool` event: the tool's name, and in `refs` the paths it read |
| `stage.file` | a `file-change` event: in `refs`, the paths it changed |
| `stage.usage` | a `usage` event: the counts it reported |
| `stage.warning` | a `warning` event: its code |
| `stage.error` | an `error` event: its code |
| `stage.result` | a `completion` event: a result the runtime or a check reported, which does not end the attempt |
| `stage.finished` | the attempt's end, once per attempt: logged when its final state is stored, with its outcome and, on a failure, the code of its last error |
| `tracker.write` | an event that reports a tracker write |
| `stage.other` | an event of a kind this version does not map. Its kind alone, so nothing is lost and nothing leaks. |

#### Run events

From now on, the engine stores an event at each of a run's transitions, in the run's sequence:

- **`run.created`:** a plan was approved and the run recorded.
- **`run.started`:** the run began, or a round began.
- **`run.waiting`:** the run is paused. `gate.kind` says on what: `review`, `input`, `permission`, or `check`. `gate.stage` names the stage, and `gate.id` the decision's ID.
- **`run.decided`:** a person answered a gate. `gate` names it again, and `gate.verdict` is `approved`, `changes-requested`, `answered`, `granted`, or `refused`. The answer's text, a person's feedback, and an input's answer are content, and are never in the envelope.
- **`run.resumed`:** an interrupted or stopped run was started again.
- **`run.cancelling`:** someone asked to cancel the run.
- **`run.finished`:** the run reached an end, with its `outcome`.

Runs that ended before this have only their stage events. Nothing is made up for them.

#### Sequence

**`sequence` numbers every event of a run, from 1, across every stage, attempt, and round.**

- It only increases, and an event's number never changes.
- A reader must not assume there are no gaps.
- `RunEvents`' cursor is this number ([ADR-001](001-headless-engine-api.md#events)), so one cursor resumes a run's stream.
- It is stored with each event, because nothing else orders events from attempts that ran side by side.
- The backfill numbers events stored before the log existed in the order they were stored, run by run ([Backfill](#backfill)).
- The number within an attempt stays, as `attemptSequence`.

#### Parents

`parent` is the `sequence` of the event this one follows from, in the same run:

- a stage event's parent is its attempt's `stage.started`;
- `stage.started`'s parent is the `run.started` or `run.resumed` of its round;
- `run.decided`'s parent is the `run.waiting` it answers.

Events stored before run-level events existed have no `run.started` to point at, so their `stage.started` has no parent.

#### Refs

`refs` holds references a reader can follow on this machine, or match against another record. It never holds what they point at:

- `artifacts`: the digests of artifacts the event produced or read;
- `paths`: files a tool read or changed, relative to the run's working directory, with `/` as the separator. A path outside it, or an absolute one, is left out, because it can name a person's home directory or another project.

#### Units

- **Times** are RFC 3339 in UTC, with nanoseconds.
- **Durations** are whole milliseconds, in fields ending `Ms`.
- **Tokens** are counts: `inputTokens`, `cacheWriteTokens`, `cacheReadTokens`, and `outputTokens`. `turns` counts the model's turns.
- **Cost** is `costMicros`, whole millionths of a US dollar, so it adds up without rounding. `costSource` is `reported`, when the runtime reported it, or `estimated`, when Inkuna priced the tokens. `premiumRequests` carries a runtime's own unit where it bills in one. How cost is reserved, and what to do when usage is unknown, is ADR-005's.

#### Correlation

`correlation` holds the IDs that tie an event to other records. Each one is present only when it exists:

- `operation`: the operation ID of the request that caused a run event ([ADR-001](001-headless-engine-api.md#retries-and-operation-ids));
- `a2aTask` and `a2aContext`: the A2A task and context the event belongs to;
- `call`: the model call, which a `UsageRecord` for the same call carries too.

#### Redaction

**The envelope is facts only.** Redaction does not depend on finding secrets, because no field can carry free text from a run:

- **Never carried:** message text, a prompt, tool arguments or output, file content, an error's message, a person's feedback or answer, and a secret value.
- **Carried:**
  - IDs that Inkuna made;
  - names from the configuration and the plan: stages, agents, runtimes, and tools;
  - the model's name, codes from closed sets, counts, times, digests, and relative paths.

The content stays in the store, beside the log and outside it. The engine serves it to a local caller through a call of its own, which the engine's public types name. A golden fixture fails when a field is added that could carry text.

#### Delivery

The envelope follows ADR-001's stream rules: stored first and then sent live with no gap and no repeat, a bounded buffer per subscriber, and an error rather than an empty stream for an expired cursor. In addition:

- **Written once.** An event's facts are written when it is appended and never change. A reader that reads an event twice gets the same bytes at the same `schemaVersion`.
- **Immutable.** A stored event is never changed. A later fact is a later event.
- **Order within a run only.** There is no order between runs.
- **Kept as long as the run's history.** Deleting a run deletes its events. A cursor into a deleted run gets `ErrNotFound`.

#### Versions

- **Not a change of version:** adding a kind, an optional field, or a value to an open set. A reader ignores what it does not know.
- **A new `schemaVersion`:** removing or renaming a field, changing a field's type, unit, or meaning, making an optional field always present, and adding a value to a closed set (`outcome`, `gate.kind`, `gate.verdict`, `error.code`).
- **Old versions stay readable.** The engine serves the newest version. A request may name an older one it still builds, and it refuses one it does not know ([ADR-001](001-headless-engine-api.md#compatibility)).

### Left open

| Question | Settled by |
| --- | --- |
| Which databases besides SQLite, and when | the issue that adds a second backend |
| How a connection is set up: pooling, timeouts, TLS | the same issue |
| Whether several engines share one database, and what keeps their machine-local state apart. Until then, one engine owns a store. | a later record, before any store is shared |
| Moving an existing SQLite store into another database | its own issue |
| Who may read which runs in a shared database | ADR-002, or a record it names |
| A public storage extension point | a later record, once the interface has settled |
| Whether sinks receive the envelope. The audit `run.event` is unchanged until then. | [ADR-019](019-sink-delivery.md): an event sink receives it |
| Events of planning, which belong to a task before there is a run | a later kind under a `plan` scope, when a reader needs them |
| The call that serves a run's content to a local caller | the issue that defines the engine's public types |
| The error codes' closed set | the issue that builds the log (#81) |
| How cost is reserved, and what unknown usage means | ADR-005 |
| How the envelope maps to OpenTelemetry | the issue that offers OpenTelemetry export |

## Consequences

**Easier:**

- An organization can, later, keep its engines' state in a database it governs, without a second design for the event log.
- A backend is checked by one contract suite, not by reading SQL.
- Every reader parses one format, written once, that can leave the machine without a transcript.
- A run's stream is resumed from one number, and what happened to the run is in it.

**Harder:**

- **The store moves behind the interface piece by piece.** Until it has, the engine depends on both the interface and `*storage.Store`, and only the areas behind the interface can live elsewhere.
- **Each backend carries its own SQL and migrations,** and a change to the store's data changes each of them.
- **Every build carries every backend,** with its driver.
- **Appending writes twice:** the event for the view, and its facts for the log. Both commit together.
- **Every event kind needs a mapping.** A kind added to `domain.RunEvent` is logged as `stage.other` until its mapping is written.

**What later work must keep true, and where Go enforces it:**

| Rule | Where Go enforces it |
| --- | --- |
| Every backend keeps the interface's promises | the contract suite in `internal/storage`, run against SQLite in `task test` |
| `pkg/` names no storage type | `pkg/inkuna/publicapi_test.go` |
| `pkg/event` imports nothing else from Inkuna | a dependency test in `pkg/event` |
| The envelope carries no free text | the golden fixture in `pkg/event`, and a test that every string field is an ID, a name, a code, a digest, or a relative path |
| An event and its facts commit together, and so do a transition and its event | contract tests in which a failed write keeps neither |
| A run's sequence only increases, across attempts that run side by side | a contract test |
| Every event kind maps to an envelope kind | a test over `domain.EventKind`'s values |
| No secret is in `inkuna.yaml` or the store | the `store` section names a secret and never holds its value, and config decoding refuses a value |

Revisit this if a second backend needs the interface to name SQLite or a machine-local value. Revisit it too if a reader outside the machine needs content: that reader would get its own, separately authorized call, never a wider envelope.
