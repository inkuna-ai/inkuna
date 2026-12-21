---
title: "ADR-020: OpenTelemetry export is an extension on the official SDK, built from what sinks receive"
lastUpdated: 2026-12-21
author: Brandon Manning
tags: [architecture, extensions, events, config]
status: current
---

# ADR-020: OpenTelemetry export is an extension on the official SDK, built from what sinks receive

The issue that needs this decision: #204, for INK-37. The code follows in two issues: the check facts on the envelope and the attempt on usage records, then `pkg/otel`.

## Context

A module that embeds Inkuna can already receive every run event, as the envelope `pkg/event.Event` defines, and every model call, as `extension.UsageRecord`, through event and usage sinks ([extensions.md](../extensions.md#event-sink)). Delivery is at least once, in order, under a stable ID, with retries and dead letters ([ADR-019](019-sink-delivery.md)). People who run Inkuna on a server want what it does in the tools they already watch: traces in an OpenTelemetry backend, and metrics in Prometheus. [ADR-009](009-store-behind-an-interface.md) and ADR-019 left this issue to decide how the envelope maps to OpenTelemetry.

What constrains the answer:

- **Export is optional.** Inkuna's own binary does not export anything, and does not link an exporter. A sink that is registered receives every record of its kind, so an exporter must be something a build chooses to add, not something `inkuna.yaml` switches on.
- **Nothing from a run's content leaves.** The envelope holds no message, prompt, command, tool input or output, error message, or answer, and a usage record holds counts and figures only ([SECURITY.md](../../SECURITY.md)). The export must not add any of these.
- **Delivery guarantees hold.** A collector that is down must not lose spans while the outbox marks the records delivered.
- **What the envelope has today.** `stage.finished` names its attempt, outcome, duration, and error code. `run.finished` has its outcome and its duration since `run.created`. A check reports a `stage.result` or a `stage.error` with no timing and nothing that says which check it was. A usage record names its run and stage, but not the attempt that made the call. Planning calls belong to a task and have no run.
- **Names become a contract.** Dashboards and alerts are built on span names, metric names, and attribute keys, so renaming one breaks them.

## Options

**How to export:**

1. **The official OpenTelemetry Go SDK and its OTLP exporters, in `pkg/otel` in this module.** gRPC and HTTP, TLS, compression, the standard `OTEL_*` variables, and a Prometheus exporter come maintained. `go.mod` carries the SDK, but no Inkuna binary imports the package.
2. **The SDK in a nested module** (`extensions/otel` with its own `go.mod`). Inkuna's `go.mod` stays free of it, at the cost of a second module in CI, linting, dependency updates, and releases.
3. **A hand-written OTLP/HTTP JSON encoder, with no dependency.** Small, but Inkuna would own a protocol encoding and lose gRPC, mTLS, and the Prometheus exporter.

**How spans form traces:**

1. **One trace per task.** Planning calls and every run of the task share it.
2. **One trace per run.** Smaller traces, with planning calls in a trace of their own.

**Checks:**

1. **Each check is a span**, from new optional facts on the event that reports it.
2. **The evaluation attempt's span stands for its checks.** No envelope change.

**How Prometheus gets metrics:**

1. **OTLP push only.** An OpenTelemetry Collector or Prometheus's own OTLP receiver takes them.
2. **OTLP push, and an opt-in `/metrics` endpoint to scrape.**

## Decision

Option 1 for export, traces, and checks. Option 2 for Prometheus.

### The extension

`pkg/otel` is an `extension.Extension` named `otel`. It registers an event sink and a usage sink, `otel/events` and `otel/usage`, and exports with the OpenTelemetry Go SDK:

```go
package otel

// New returns the extension. A module that embeds Inkuna adds it to
// pkg/inkuna.Options.Extensions or pkg/engine.Options.Extensions.
func New() extension.Extension
```

- **Inkuna's binaries never import it.** A test lists the dependencies of `inkuna` and `inkunactl` and fails if either links a `go.opentelemetry.io` package.
- **Configured** under `extensions.otel` in `inkuna.yaml`, decoded strictly ([extensions.md](../extensions.md#configuration)). The standard `OTEL_EXPORTER_OTLP_*` and `OTEL_SERVICE_NAME` variables override the section, as the environment overrides `inkuna.yaml` everywhere.
- **Off until it has somewhere to send.** With no `endpoint` in the section and none in the environment, the sinks take every record without exporting it, and the capability `otel.export` reports export as off.
- **Header values come only from the environment** (`OTEL_EXPORTER_OTLP_HEADERS` and the per-signal variables), never from `inkuna.yaml`, since they usually hold a token. `OTEL_*` variables are not part of a worker's or a check's baseline environment, so a worker never sees them. A test checks that.

```yaml
extensions:
  otel:
    endpoint: https://collector.example.com:4318
    protocol: http/protobuf     # or grpc
    serviceName: inkuna         # service.name, "inkuna" by default
    maxAge: 168h                # older records are taken without exporting them
    traces:
      enabled: true
    metrics:
      enabled: true
      interval: 60s
      attributes: [project, agent, stage]   # opt-in, each one named
      prometheus:
        listen: 127.0.0.1:9464  # off unless set
```

Every key is optional. Durations are Go durations, and a value of zero or less is refused.

### Delivery

- **Spans are exported synchronously.** A span processor of `pkg/otel`'s own collects the spans a record ends, and `Record` passes them to the OTLP exporter and returns its error. A collector that is down makes the sink refuse the record, and the outbox retries it and, after a day, sets it aside as a dead letter ([ADR-019](019-sink-delivery.md#dead-letters)). The SDK's batch processor is not used: it returns before exporting, so the outbox would count a lost span as delivered. The SDK's own retry is off, since the outbox retries, and an export times out after 30 seconds, inside the outbox's minute.
- **Refusals that cannot succeed are permanent.** An OTLP response the request can never pass, an HTTP 4xx other than 408 and 429 or a gRPC `InvalidArgument`, is wrapped in `extension.Permanent`, so the record becomes a dead letter at once.
- **The same record is the same span.** Trace and span IDs are derived from the record ([IDs](#ids)), so a record offered again sends the same span, which a backend can drop as a duplicate.
- **Metrics are recorded when a record is taken** and pushed every `metrics.interval`, with cumulative temporality, which is what Prometheus reads. A failed push loses nothing, since the next one carries the totals. The totals are kept in memory: a restart begins them again, which Prometheus reads as a counter reset, and a record offered again after a crash is counted again. `inkunactl usage export` and the usage sinks stay the exact figures. Metrics are for watching trends.
- **Old records are not exported.** A record that ended more than `maxAge` (7 days) before it is delivered is taken without being exported, and counted in `inkuna.otel.records.skipped`. The first start of a usage sink queues every usage row ever stored ([extensions.md](../extensions.md#usage-sink)), and this keeps that backfill and a long backlog from sending history a backend would place far in the past.
- **`otel/events` can be narrowed** to the kinds that make spans and metrics (`run.finished`, `stage.finished`, `stage.result`, `stage.error`) with `outbox.sinks.otel/events.kinds`. Other kinds are taken and dropped by the extension, so narrowing only saves the outbox the work.

### Traces

```mermaid
flowchart TB
    Trace["trace: one per task"]
    Plan["inkuna.model_call<br/>(a planning call, kind orchestrator)"]
    Run["inkuna.run"]
    Attempt["inkuna.stage<br/>(an attempt: a worker, a remote agent,<br/>an evaluation step, a review)"]
    Check["inkuna.check"]
    Call["inkuna.model_call<br/>(a worker or peer call)"]
    Trace --> Plan
    Trace --> Run
    Run --> Attempt
    Attempt --> Check
    Attempt --> Call
```

| Span | Made from | Starts and ends | Parent |
| --- | --- | --- | --- |
| `inkuna.run` | `run.finished` | its time less its duration (when the run was created), to its time | none |
| `inkuna.stage` | `stage.finished` | its time less its duration, to its time | the run |
| `inkuna.check` | a `stage.result` or `stage.error` with check facts | its time less the check's duration, to its time | the attempt |
| `inkuna.model_call` | a usage record | its `startedAt` to its `finishedAt` | the attempt, or the run for a record from before attempts were kept; none for a planning call |

- **Remote calls.** A remote agent's step is an attempt with the runtime `remote` ([remote-a2a.md](../remote-a2a.md)), and each call to a model provider is a model call span, so both are covered.
- **Planning.** Every planning call, the orchestrator's and Jev's, is a model call span at the root of its task's trace, named by its step (`title`, `staffing`, `branching`, `jev`). A planning call with no task has a trace of its own.
- **A run that ends more than once.** A run resumed after it ended finishes again, and its span is exported again under the same ID, from its creation to its new end. A backend may show both; the later one covers the whole run.
- **Status.** `succeeded` is OK. `failed` and `interrupted` are Error, with the error code as the description when there is one, never a message. `cancelled` is left unset.
- **Not spans.** Tool calls, file changes, messages, warnings, gates, and tracker writes. They have no duration in the envelope, and a span made at the end of an attempt would need state a crash could lose. See [Left open](#left-open).

#### IDs

The trace ID is the first 16 bytes of SHA-256 of `inkuna/trace`, the installation, and the task, each followed by a zero byte. A span ID is the first 8 bytes of SHA-256 of `inkuna/span`, the installation, the span's name, and its key, each followed by a zero byte:

| Span | Key |
| --- | --- |
| `inkuna.run` | the run |
| `inkuna.stage` | the run, the attempt |
| `inkuna.check` | the run, the attempt, the check's position |
| `inkuna.model_call` | the usage record's ID |

An ID that comes out all zeros, which OpenTelemetry treats as invalid, has its last byte set to 1. The IDs are produced by an `IDGenerator` of `pkg/otel`'s, with the start and end times set from the record, so the SDK builds every span itself.

#### Span attributes

Spans describe one run, so they carry its IDs. They carry only what the record has, and never the principal.

| Attribute | Spans | From |
| --- | --- | --- |
| `inkuna.installation`, `inkuna.project`, `inkuna.task`, `inkuna.run` | all, as far as they apply | the record |
| `inkuna.round` | run, stage, check, model call | the record |
| `inkuna.outcome` | run, stage, model call; `passed` or `failed` on a check | the record |
| `inkuna.error.code` | stage, check | `event.ErrorCode` |
| `inkuna.stage`, `inkuna.attempt`, `inkuna.attempt.number`, `inkuna.runtime` | stage, check, model call | the record |
| `inkuna.check.position`, `inkuna.check.exit_code` | check | the check facts |
| `inkuna.call`, `inkuna.call.kind`, `inkuna.call.turn`, `inkuna.agent` | model call | the usage record |
| `inkuna.tokens.input`, `.cache_write`, `.cache_read`, `.output`, `.reasoning` | stage, model call | the usage counts |
| `inkuna.cost.micros`, `inkuna.cost.source`, `inkuna.usage.confidence` | stage, model call | the usage figures |
| `gen_ai.*` | model call | the model asked for and used, the agent, and the token counts, under the names OpenTelemetry's generative AI conventions give them at the version the SDK pins |

The `inkuna.*` names are the contract. The `gen_ai.*` conventions are still in development, so their names follow the SDK's version and may change with it.

### Check facts on the envelope

A `stage.result` or `stage.error` that reports a check carries what the check record already has, in a new optional field:

```go
// Check is the check a KindStageResult or KindStageError reports, set
// only on an evaluation stage's events about its checks. Never its
// command, its label, or its log.
type Check struct {
	// Position is the check's place among its stage's commands, from 1.
	Position int `json:"position"`
	// DurationMs is whole milliseconds from its start to its end.
	DurationMs int64 `json:"durationMs"`
	// ExitCode is set when the command exited. One that could not start,
	// or that a signal stopped, has none.
	ExitCode *int `json:"exitCode,omitempty"`
}
```

`event.Event` gains `Check *Check` (`json:"check,omitempty"`). Adding an optional field keeps `SchemaVersion` at 1. The run event log stores the facts beside the event, so `inkunactl run events`, `pkg/engine.RunEvents`, and every event sink receive them too. Events logged before the field existed have none and make no check span.

### The attempt on usage records

`extension.UsageRecord` gains `Attempt string` (`json:"attempt,omitempty"`), the step run that made the call, and the `usage` table stores it. A worker or peer call names it; a planning call and a row stored before the column existed do not. It is additive: the record's ID and every other field stay as they are.

### Metrics

| Metric | Type, unit | Recorded from | Attributes |
| --- | --- | --- | --- |
| `inkuna.run.duration` | histogram, `s` | `run.finished` | `inkuna.outcome` |
| `inkuna.stage.duration` | histogram, `s` | `stage.finished` | `inkuna.outcome`, `inkuna.runtime`, `inkuna.error.code` |
| `inkuna.check.duration` | histogram, `s` | a check's event | `inkuna.outcome` |
| `inkuna.model_call.duration` | histogram, `s` | a usage record | `inkuna.call.kind`, `inkuna.runtime`, `inkuna.model`, `inkuna.outcome`, `inkuna.cost.source` |
| `inkuna.model_call.tokens` | counter, `{token}` | a usage record | the model call's, and `inkuna.token.type` (`input`, `cache_write`, `cache_read`, `output`, `reasoning`) |
| `inkuna.model_call.cost` | counter, `USD` | a usage record with a cost | the model call's |
| `inkuna.model_call.premium_requests` | counter, `{request}` | a usage record with premium requests | the model call's |
| `inkuna.otel.records.skipped` | counter, `{record}` | a record past `maxAge` | `inkuna.record.kind` (`event`, `usage`) |

Each histogram's count is how many there were, so there is no separate counter of runs, attempts, checks, or calls. `inkuna.model` is the model the stream named, or the one asked for when it named none. A call with an unknown cost adds nothing to `inkuna.model_call.cost` and is counted by `inkuna.cost.source="unknown"` on the duration. Cost is in US dollars, from whole millionths. The resource carries `service.name`, `service.version` (Inkuna's), and `service.instance.id` (the installation).

**What default metrics leave out.** Every default attribute has a value from a closed set or from configuration a person wrote: outcomes, error codes, call kinds, cost sources, token types, runtimes, and models. These are never metric attributes, at any setting: the run, task, attempt, call, principal, issue, path, tool, digest, and any text. `metrics.attributes` can add `project`, `agent`, and `stage`, each by name, since each is bounded by what a data directory holds but can grow with it. A name outside those three is refused when `inkuna.yaml` is read.

### Prometheus

Metrics are pushed over OTLP, which an OpenTelemetry Collector or Prometheus's OTLP receiver accepts. `metrics.prometheus.listen` also serves them at `/metrics` on that address, through the SDK's Prometheus exporter, for a Prometheus that scrapes. It is off unless set. It serves only `/metrics`, with no authentication, so an address other than loopback exposes the metrics to whoever can reach it. The address is the operator's to choose, and Doctor names it. A port already in use stops startup, naming the address.

### As built

`pkg/otel` (#207) keeps every decision above. It differs from the text above in four details, each recorded here, not changed in place:

- **A refused credential is retried.** An HTTP 401 or 403 is not permanent, besides 408 and 429. Fixing the credential lets the same record through, so dead-lettering every record until then would only add a redelivery to the fix. An OTLP partial success that rejected the span is permanent, since the collector would reject it again.
- **Whether export is off, and the `/metrics` address, are logged.** A capability's label is fixed when it is registered, before the section is read, and an extension has no Doctor row. The capability `otel.export` is always registered, and the app logs at start that export is off, or which address it serves.
- **Stage spans carry no token counts or costs.** A `stage.finished` holds no usage, so the counts and costs are on the attempt's model call spans.
- **Only the trace exporter's retry is off.** The metric exporters keep the SDK's retry, bounded by the 30-second export timeout. A failed push loses nothing, since the next one carries the totals.

### Left open

| Question | Settled by |
| --- | --- |
| Tool calls, warnings, and gates as span events or log records, and how long a run waits on people | a later issue, with the envelope facts a gate's wait needs |
| Passing trace context (`traceparent`) to remote agents, so their spans join the run's trace | a later issue, when a remote agent reports spans |
| The principal on spans | a later issue, when an operator needs it, with a setting to turn it on |
| Exporting the audit events | not planned: they are records, kept by audit sinks |

## Consequences

- A server's operator gets traces and Prometheus metrics by adding one extension to the build that embeds Inkuna, configured in `inkuna.yaml` and the standard `OTEL_*` variables. A build without it is unchanged and links none of the SDK.
- Span and metric names, attribute keys, and the ID derivation are a public format. Renaming one, or changing how IDs are derived, needs a new record. Adding a span, a metric, or an attribute does not.
- `go.mod` gains the SDK, its OTLP exporters, and the Prometheus exporter with `prometheus/client_golang`, and dependency updates cover them.
- The envelope gains `event.Check`, and `extension.UsageRecord` gains `Attempt`. Both are additive, and both need a migration.
- A collector that is down holds `otel/events` and `otel/usage` back like any refusing sink, and after a day their records become dead letters, which `inkunactl sinks redeliver` can offer again within `maxAge`.
- Go enforces this in `pkg/otel` (the mapping, the IDs, synchronous export, permanent refusals, the attribute allowlist, and strict configuration, each with tests against the SDK's in-memory exporter), `pkg/event` and `internal/storage/eventlog` (the check facts), `internal/storage` and `internal/app` (the attempt on usage records), `internal/runtime` (no `OTEL_*` in a worker's environment), and a test that Inkuna's binaries link no `go.opentelemetry.io` package.
- This is worth revisiting if the generative AI conventions become stable and a backend needs their names alone, or if a receiver needs spans for work still running.
