---
title: "ADR-019: Sinks get records at least once, in order, set aside as dead letters, from a bounded outbox that keeps them for a set time"
lastUpdated: 2026-12-19
author: Brandon Manning
tags: [architecture, extensions, storage]
status: current
---

# ADR-019: Sinks get records at least once, in order, set aside as dead letters, from a bounded outbox that keeps them for a set time

The issue that needs this decision: #191, for INK-36. The code follows in two issues: delivery (dead letters, the backlog cap, retention, redelivery, and the tests that repeated delivery counts once), then the event sink.

## Context

A module that embeds Inkuna can register audit and usage sinks ([extensions.md](../extensions.md#audit-sink)). Each record is stored in the `outbox` table in the transaction of the row it comes from, and one loop per sink hands the records of its kind to it (`internal/app/outbox.go`). What is already true, and this record keeps:

- **Durable and in order.** A record is in SQLite before any sink sees it, and a sink gets the records of its kind in the order they were queued. A crash loses nothing: how far a sink got (`outbox_sinks.delivered_through`) is saved after each batch, so a restart carries on, offering again at most the batch that was in flight.
- **Stable IDs.** An audit event is `<installation>/audit/<outbox id>`, a usage record `<installation>/<usage row id>`. The ID is the same at every offer, and a usage row is queued at most once (`outbox.usage_id` is unique, [ADR-018](018-normalized-usage.md)).
- **Retries back off.** A refusal, a panic, or a call that does not answer within a minute is offered again after a wait that doubles from a second to five minutes. A sink has one call running at most.
- **A sink never holds up a run.** Queueing is one insert in a transaction Inkuna was writing anyway, and nothing waits for a sink.
- **No content leaves.** Records are built from rows already stored and redacted. An audit event never carries a run event's summary, and a usage record never a prompt ([SECURITY.md](../../SECURITY.md)).
- **Deleting history never touches the outbox**, so a usage sink never misses a call.

What is not true yet:

- **A record a sink keeps refusing blocks every record after it, forever.** Doctor shows the sink stuck, but nothing lets it move on.
- **The outbox has no bound and is never pruned.** A sink that is down, or one a build no longer registers, keeps every record of its kind on disk. [extensions.md](../extensions.md#open-questions) leaves outbox retention open.
- **What may leave the machine, and for how long it is kept, is not written in one place.**
- **Sinks do not receive the run event envelope.** [ADR-007](007-run-event-envelope.md) and [ADR-009](009-store-behind-an-interface.md) left that question to this issue. The audit `run.event` carries a few facts as strings; `pkg/event.Event` carries all of them, typed, and is already the format of `inkunactl run events` and `--jsonl` ([ADR-017](017-cli-output-exit-codes-noninteractive.md)).

## Options

**When a refused record stops blocking its sink:**

1. **When the sink says it never will, or after a day of refusals.** A sink marks a permanent refusal with `extension.Permanent`, and any other refusal is retried for 24 hours. Adds one function to `pkg/extension`.
2. **Only after a day.** No new API, but a record a sink can never take, such as one its receiver rejects as malformed, holds up the sink for a day.
3. **Never on its own.** A person sets a record aside from the CLI. Nothing is ever skipped unseen, but one bad record stops the sink until someone notices.

**How a backlog is bounded:**

1. **A cap per sink; the oldest past it become dead letters.** Runs never wait, nothing is dropped without a trace, and what overflowed can still be offered again.
2. **A cap per sink; new records are not queued past it, and are counted.** Simpler, but what was not queued is lost for good.
3. **Disk is the bound.** Nothing changes, and a sink that is down for weeks fills the disk.

**How long records are kept:**

1. **Delivered records for 30 days, dead letters for 90**, both set in `inkuna.yaml`. A sink added later still gets the last month.
2. **Delete a record once every sink of its kind has it.** The smallest database, but a sink added later gets nothing already delivered.
3. **Keep everything, and prune by hand.** Nothing is lost by default, and nothing bounds the disk.

**Whether sinks receive the envelope:**

1. **A new `EventSink` for `pkg/event.Event`**, delivered through the same outbox. The audit `run.event` stays as it is.
2. **An optional envelope field on `AuditEvent`.** One kind of sink, but two contracts in one record, and an audit sink that wants only approvals would be sent every run event.
3. **Not now.** Sinks stay as they are, and a receiver that wants a run's events reads them some other way.

## Decision

Option 1 in each case.

### Delivery

These are the guarantees an audit, usage, or event sink can rely on:

- **At least once.** Every record queued while a sink is registered is offered to it until it accepts it, it becomes a dead letter, or retention removes it ([Retention](#retention)). A record may be offered again after it was accepted: after a crash, and after a call that outlived its minute but later succeeded.
- **One ID per record, at every offer.** A sink makes delivery exactly once by ignoring an ID it has already accepted. The IDs stay as they are, and an event is named by its installation, run, and sequence ([The event sink](#the-event-sink)). An ID never names two records, and a record is never queued under two IDs: a usage row is queued once, a run event once, and a dead letter offered again keeps its ID.
- **In order, per sink.** A sink gets the records of its kind in the order they were queued. A dead letter offered again is the one exception: it comes when it is queued for redelivery, ahead of records not yet offered.
- **Retried with backoff.** A refusal, a panic, or a call that does not answer within a minute is offered again after a wait that doubles from a second to five minutes. Nothing after it is offered meanwhile.

### Dead letters

A record a sink cannot take is set aside as a dead letter, and the sink goes on to the next one:

| Reason | When |
| --- | --- |
| `permanent` | The sink returned an error wrapped in `extension.Permanent(err)`, at the first such refusal. |
| `refused` | The sink has refused the same record, in any other way, for `outbox.deadLetterAfter` (24 hours by default) since its first refusal in a row. |
| `backlog` | The sink's backlog passed `outbox.maxBacklog`, and the record was among the oldest ([Bounds](#bounds)). |

```go
// Permanent marks a refusal that offering the same record again cannot fix,
// such as a record the receiver rejects as malformed. The record becomes a
// dead letter at once, and the sink is given the next one.
func Permanent(err error) error

// IsPermanent reports whether err, or an error it wraps, came from Permanent.
func IsPermanent(err error) bool
```

A panic and a timeout are never permanent. A dead letter keeps the record where it is in the outbox, and adds its sink, reason, last error, number of refusals, and when it was set aside. It is shown and offered again like this:

- **Doctor.** Each sink's row adds how many dead letters it has and how many were discarded, and the newest one's reason, error, and time. Its status stays what delivery makes it: `ready` while the sink is taking records, `error` while it is stuck on one, `missing` when the build does not register it.
- **`inkunactl sinks`** lists each sink the data directory has had, with its kind, backlog, dead letters, and last error. **`inkunactl sinks dead NAME`** lists a sink's dead letters, newest first. Both are read-only and run beside the app.
- **`inkunactl sinks redeliver NAME (--all | ID...)`** queues dead letters to be offered again, with their IDs unchanged, the next time a build with that sink starts. It takes the data directory lock and refuses while the app runs, as every write from the CLI does ([ADR-002](002-foreground-cli-runs.md)). A redelivered record that is refused again becomes a dead letter again, by the same rules.
- **`inkunactl sinks forget NAME`** removes a sink the build no longer registers, with its dead letters, so its records can be pruned. It refuses a sink the data directory's last start registered, so a typo cannot drop a live sink's place.

The commands use the JSON envelope and exit codes of [ADR-017](017-cli-output-exit-codes-noninteractive.md).

### Bounds

No sink can make a run wait, and none can grow the outbox without limit:

- **Memory.** A loop reads 100 records at a time, and a sink has at most one call running, however long it hangs.
- **Backlog.** A sink holds at most `outbox.maxBacklog` undelivered records (100,000 by default). Past it, the oldest become dead letters with the reason `backlog`, in one statement. The cap is applied at start and at least once a minute after, apart from the delivery loops, so a hung sink cannot keep it from being applied. A backlog can pass the cap briefly, by what is queued in between.
- **Dead letters.** A sink keeps at most `outbox.maxDeadLetters` dead letters (100,000 by default) and keeps each for at most `outbox.keepDeadLetters`. Past either, the oldest are discarded, and Doctor and `inkunactl sinks` count how many were, so a loss is never silent.
- **Writes.** Queueing stays one insert in the writer's transaction. Nothing on the write path reads a sink's state or the backlog.

A sink the build does not register is held to the same bounds. Its records stay queued for it, within the cap, until a build with it starts again or `inkunactl sinks forget` removes it.

### Retention

- **Delivered records.** A record is deleted once every sink of its kind that the data directory has has accepted it, skipped it ([Export controls](#export-controls)), or set it aside, and it was queued more than `outbox.keepDelivered` ago (30 days by default). Until then, a sink added later is given it.
- **Dead letters.** Kept for `outbox.keepDeadLetters` (90 days by default) after they were set aside, then discarded and counted. The record goes with its last dead letter.
- **Backfill.** The first usage sink a data directory has is still given every usage row stored, once ([extensions.md](../extensions.md#usage-sink)). A sink added later gets what is still kept, and `inkunactl usage export` writes any period from the `usage` table.
- **Pruning** runs at start and then hourly, in small transactions, so it never holds the write lock for long.
- **Deleting history** still leaves the outbox alone. What a sink has already received is the receiver's to keep or delete.

### Export controls

What leaves the machine is set in Go, and an operator can narrow it but never widen it:

- **Only sinks compiled into the binary receive records.** `inkuna.yaml` cannot add one, and with no sink of a kind nothing of that kind is queued.
- **What each record carries** is listed in [extensions.md](../extensions.md) for each kind. No record carries a prompt, a message, a tool's input or output, a file's content, an error's message, an answer a person wrote, or a secret. Records do carry identifiers: project, task, run, and stage IDs, agent and model names, principal IDs, the path of a file Inkuna saved, paths inside a repository, tracker issue keys and URLs, digests, and counts. An operator who must keep any of those in the machine narrows the sink's kinds or leaves it out of the build.
- **Narrowing a sink.** `outbox.sinks.<name>.kinds` lists the kinds a sink receives, for an audit sink (`approval`, `config.save`, ...) or an event sink (`run.finished`, `stage.usage`, ...). Records of other kinds are passed over, never offered, and count as taken. A kind the build does not know is refused when `inkuna.yaml` is read. A usage sink receives every call and cannot be narrowed, since its sums would no longer add up.
- **Retention** bounds how long a record stays in the outbox on the machine ([Retention](#retention)).

```yaml
outbox:
  maxBacklog: 100000
  maxDeadLetters: 100000
  deadLetterAfter: 24h
  keepDelivered: 720h
  keepDeadLetters: 2160h
  sinks:
    example/audit:
      kinds: [approval, config.save, rules.save]
```

Durations are Go durations, as in `timeouts`. Every key is optional and decodes strictly. A value of zero or less is refused, so a bound cannot be turned off by mistake.

### The event sink

```go
// EventSink receives every run event Inkuna records, as the envelope
// pkg/event defines, delivered as audit events are. Record must be
// idempotent on the event's Installation, Run, and Sequence.
type EventSink interface {
	Record(context.Context, event.Event) error
}
```

- **Registered** with `Registrar.EventSink`, and named as the other sinks are: `example/events`, then `example/events-2`.
- **Queued** as the `event` kind, in the transaction that appends the event to the run event log ([ADR-009](009-store-behind-an-interface.md)), with the facts that were written there. A sink receives what `inkunactl run events` returns for the same event.
- **Every kind**, `stage.message` and `stage.usage` included: the envelope holds no text from a run, so none is left out for content. A sink can be narrowed by kind like an audit sink.
- **No backfill.** An event sink gets the events recorded from its first start on, and whatever its kind still has in the outbox. A run's earlier events can be read through `pkg/engine.RunEvents`.
- **The audit `run.event` stays as it is**, and is still queued for audit sinks. A build with both kinds of sink queues a run event twice, once for each, under two IDs that each sink keeps apart.
- **Schema versions** follow `pkg/event.SchemaVersion`. A sink receives the newest version the build writes.

```mermaid
stateDiagram-v2
    [*] --> Queued: stored in the transaction of its row
    Queued --> Offered: the sink's loop reaches it
    Offered --> Delivered: Record returned nil
    Offered --> Waiting: refused, panicked, or timed out
    Waiting --> Offered: after a wait, doubling to 5 minutes
    Offered --> Dead: Permanent error
    Waiting --> Dead: refused for 24 hours
    Queued --> Dead: past the backlog cap
    Queued --> Delivered: a kind the sink is narrowed away from
    Dead --> Queued: inkunactl sinks redeliver
    Delivered --> [*]: pruned after 30 days
    Dead --> [*]: discarded after 90 days or past the cap, and counted
```

### Proving it counts once

- **`internal/app`**: a sink that remembers the IDs it accepted is offered records again by every route there is: a crash before progress was saved, a call that outlived its minute and then succeeded, and a dead letter redelivered after the sink had in fact taken it. It counts each usage record's tokens and µUSD by ID, and its totals equal the store's exactly. The same test counts run events by installation, run, and sequence, and audit events by ID.
- **`internal/storage`**: a usage row and a run event are each queued once, through backfill, restart, and recovery. The backlog cap, retention, and discarding never delete a record a sink still has to be offered, and their counts in `outbox_sinks` match what they removed.
- **`internal/app`**: the existing test that a hung and a refusing sink never hold up a run runs again with a sink past its backlog cap.

### Left open

| Question | Settled by |
| --- | --- |
| Redelivering dead letters from the desktop, without stopping the app | the issue that adds a sinks screen, when one is needed |
| Sinks in an embedding binary's `inkunactl` | the open question in [extensions.md](../extensions.md#open-questions) |
| Narrowing a record's fields, such as leaving out the principal | a later issue, when an operator needs it |
| How the envelope maps to OpenTelemetry | the issue that offers OpenTelemetry export |
| Not repeating deliveries outside Inkuna when a run resumes | [ADR-006](README.md#index) (INK-69) |

## Consequences

- A broken sink costs a day's delay for one record, or none when it says the refusal is permanent, not every record after it. What it could not take stays visible and can be offered again.
- The outbox has a size a person can reason about: at most the cap per sink undelivered, at most the cap per sink in dead letters, and 30 days of delivered records. A sink down for weeks loses its oldest records to dead letters and then to discarding, with a count, rather than filling the disk.
- A sink added later no longer gets everything ever queued: only what retention kept, and the usage backfill once.
- Receivers get one envelope for run events everywhere: the CLI, the engine API, and sinks. An audit sink that only wants decisions is no longer sent run events it must drop, once it is narrowed.
- `pkg/extension` gains `Permanent`, `IsPermanent`, `EventSink`, and `Registrar.EventSink`. All are additive: `Registrar` is implemented by Inkuna, not by extensions.
- `inkuna.yaml` gains the `outbox` section, and the `outbox` tables a migration: the `event` kind, dead letters, and the counts of what was discarded.
- Go enforces this in `internal/storage` (queueing, the cap, retention, and dead letters), `internal/app` (the loops, `Permanent`, and the counted-once tests), `internal/config` (the section's strict decoding and its bounds), and `cmd/inkunactl` (the `sinks` commands).
- This is worth revisiting if a receiver needs exactly-once delivery without keeping IDs, or if records must reach sinks from several machines in one order.
