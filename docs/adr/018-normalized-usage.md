---
title: "ADR-018: Usage is normalized into exact integer units, with a confidence, its sources, and one row per call"
lastUpdated: 2026-12-19
author: Brandon Manning
tags: [architecture, storage, runtime, cost]
status: current
---

# ADR-018: Usage is normalized into exact integer units, with a confidence, its sources, and one row per call

The issue that needs this decision: #184, the first change for INK-28. The stored format and provenance follow in their own issue, then the counted-once guarantees and the reconciliation tests in another.

## Context

Every model call Inkuna makes is one row of the `usage` table ([architecture.md](../architecture.md#usage-accounting)), priced as described in [cost accounting](../architecture.md#cost-accounting). Each runtime reports usage its own way. Claude Code ends a call with totals and a cost and repeats a message's usage on every content block. Codex reports session totals on `turn.completed`, with its cache reads and writes inside `input_tokens` and its reasoning inside `output_tokens`. Copilot reports only each message's output tokens, plus the premium requests used so far in the session on its result. Gemini and Grok are next (INK-143, INK-150).

Budgets (INK-74, [ADR-005](README.md#index)), the benchmark records (INK-78), and the audit view (INK-119) will build on these totals, and three things about them are not yet true:

- **They do not add up exactly.** Costs are `float64` cents (`reported_cents`, `cost_cents`, `estimated_cents`), and so are Copilot's premium requests. A total grouped by step, agent, runtime, or model can differ from the task's total in the last bits, depending on the order it was summed in.
- **Nothing says how a figure was obtained.** A row read from a call's final totals looks the same as one rebuilt from the messages of a call that was cut off, or one with a resumed session's earlier calls subtracted (`runtime.CallUsage`). Codex's `reasoning_output_tokens` are not read at all.
- **A call is counted once only in memory.** `runState.observeUsage` lets final totals replace the sum of messages and counts each message id once. Nothing in storage stops the same call from being stored twice, and a call still running when the app crashes is never stored.

What is already true, and this record keeps:

- **`pkg/event` already counts money in µUSD.** [ADR-009](009-store-behind-an-interface.md) defines `event.Usage.CostMicros` as whole millionths of a US dollar "so it adds up without rounding", and the run event log stores `cost_micros`.
- **Reported, estimated, and unknown costs are never summed as one** (`domain.CostTotal`), and an unknown cost is counted, never valued at zero.
- **Every stream line a step reads becomes a run event with a per-run sequence number**, stored with its redacted payload in `events` and as facts in `run_events` (ADR-009). Two exceptions: lines past the step's output budget are not stored, and a payload is cut at 16 KiB, which can leave it unreadable as JSON.
- **Usage rows, events, and the run event log are deleted together** with a task's or run's history (`internal/storage/delete.go`).
- **A usage sink receives every row at least once** through the outbox, keyed `installation/row id` ([extensions.md](../extensions.md#usage-sink)). `outbox.usage_id` is unique.
- **Additive changes only.** `pkg/extension` and the view documents keep their fields; new fields are added beside them.

## Options

**Money:**

1. **Integer µUSD, as ADR-009.** One integer unit in every public format. Each call is rounded once, to 10⁻⁴ cent, which is far below anything a budget or a bill distinguishes.
2. **Integer micro-cents (10⁻⁶ cent).** 100 times finer per call, but it would put a second integer money unit beside `costMicros`, with almost the same name.
3. **Keep `float64` cents and compare totals with a tolerance.** No migration, but totals would never be exact, and every reader would have to choose its own epsilon.

**Where a figure came from:**

1. **Sequence numbers of the run events it was read from.** Nothing new is stored. The events are already redacted and deleted with their run.
2. **Copy the provider's raw `usage` object onto the row.** Self-contained, but it stores a provider-specific format beside the normalized one, and a second copy that history deletion must remember.

**How sure a figure is:**

1. **One confidence per row**, describing how the row's figures were obtained.
2. **A confidence per figure** (tokens, premium requests, cost). More precise, but much wider rows and exports, for a distinction no current reader needs.

## Decision

Option 1 in each case.

### Units

- **Money is `int64` µUSD**, named `costMicros` as in `pkg/event`. A reported cost, such as Claude Code's `total_cost_usd`, is converted once, rounded half to even. An estimate is computed for the whole call from the pricing table's rates, then rounded once, half to even, never per token class. Every total is the integer sum of its calls.
- **Premium requests are `int64` thousandths** (`premiumMilli`): Copilot's multipliers (0.33, 1) are exact in thousandths. A runtime that reports more decimals is rounded half to even, and its parser's fixture test says so.
- **Tokens stay integers.** Fresh input, cache writes (with the one-hour part), cache reads, and output never overlap, as today.
- **Reasoning tokens are part of output.** `reasoningTokens` breaks `outputTokens` down. It is never added to a total or priced separately, since providers bill reasoning as output. It is absent, not zero, when the runtime does not report it.

```mermaid
flowchart LR
    Stream["runtime stream line"] --> Event["run event<br/>sequence N"]
    Stream --> Parse["provider parser<br/>field map below"]
    Parse --> State["call state<br/>finals replace messages"]
    State --> Row["usage row<br/>call key · µUSD · confidence · sources"]
    Event -. "sources: N" .-> Row
    Row --> Totals["totals<br/>integer sums"]
    Row --> Sink["usage sink · export"]
```

### Provider field map

The normalized row is filled the same way whatever the provider. Input never includes the cache, and output always includes reasoning.

| Runtime | Fresh input | Cache write · read | Output | Reasoning | Cost | Premium |
| --- | --- | --- | --- | --- | --- | --- |
| Claude Code | `input_tokens` | `cache_creation_input_tokens` (one-hour part from `cache_creation.ephemeral_1h_input_tokens`) · `cache_read_input_tokens` | `output_tokens` | not reported | `total_cost_usd`, reported | — |
| Codex | `input_tokens` − cache read − cache write | `cache_write_input_tokens` · `cached_input_tokens` | `output_tokens` | `reasoning_output_tokens`, already in output | estimated | — |
| Copilot | not reported | not reported | each `assistant.message`'s `outputTokens` | not reported | estimated from premium requests | `usage.premiumRequests` on `result` |
| Gemini | `promptTokenCount` − `cachedContentTokenCount` | — · `cachedContentTokenCount` | `candidatesTokenCount` + `thoughtsTokenCount` | `thoughtsTokenCount`, added into output | estimated | — |
| Grok | `prompt_tokens` − `prompt_tokens_details.cached_tokens` | — · `prompt_tokens_details.cached_tokens` | `completion_tokens`, plus reasoning when it is reported outside them | `completion_tokens_details.reasoning_tokens` | estimated | — |

The Gemini and Grok rows use the providers' documented API fields. When each runtime is built, its parser is checked against the CLI's real stream, with a fixture. For Grok, the fixture also shows whether `completion_tokens` already includes reasoning: when `prompt_tokens + completion_tokens + reasoning_tokens = total_tokens`, the reasoning is added into output. The rule stays the same, and only the table's wording changes.

### Confidence

Each row has one `confidence`:

| Value | Meaning |
| --- | --- |
| `exact` | The runtime's final figures for this call, as reported. |
| `derived` | Final figures for a resumed session, less the totals the session had reported before this call (`runtime.CallUsage` subtracted something). |
| `partial` | No final figures: the sum of the messages the model finished, for a call that was cut off, outran its budget, or was rebuilt after a crash. A floor, not a total. |
| `none` | The call reported nothing, such as a `text` template or a call that failed before its first usage. |
| `legacy` | Stored before this record. Its figures are as they were measured, and nothing is known about how they were obtained. |

When more than one applies, the weaker wins: a resumed call that is cut off is `partial`. Confidence covers only the figures a runtime reports at all. That Copilot never reports input is a fact of the runtime, recorded in the field map, and does not lower a Copilot row. Cost source (`reported`, `estimated`, `unknown`) stays a separate field, as today. A total carries the count of its rows at each confidence, the way `CostTotal` counts unknown calls, so a reader can tell a total that is a floor from one that is not.

### Sources

- A row names the run events its figures were read from, by their sequence numbers in the run event log (`sources`, in order). For a final total, that is the event that carried it. For a `partial` row, it is each message event that was summed.
- A `derived` row also names the row whose session totals it subtracted (`baseline`), so the subtraction can be traced through that row's sources.
- An event that carries usage is always stored, even past the step's output budget, reduced to its usage object, so a row's sources exist. Its usage object is stored whole, apart from the 16 KiB cut on the rest of the payload, so the event shows the figure as the provider wrote it.
- Payloads are not copied into usage rows or sent to sinks. A sink and the export receive the sequence numbers, which can be followed on the machine that ran the call, through the same redacted reads as any run event (`inkunactl run events`).
- Planning calls (the orchestrator and Jev) run before their run exists and have no run event log, so their rows have no sources. Tracing them is left to a follow-up issue. Their confidence still applies.

### Counted once

- **Call key.** Each runtime invocation gets a key when it starts, from what started it: the step run and its own turn counter for a worker or a peer, and the planning operation and its stage for an orchestrator call. A recovery that recomputes the key gets the same one. The `usage` table has a unique `call_key`, and storing a row whose key is already stored is a no-op that returns the stored row. If the figures differ, the step's timeline gets a warning. The first row stored stands.
- **Deltas and finals.** A message's usage counts once per message id, its last report winning. A runtime's final figures replace the sum of its messages, and messages after a final are ignored. `*_delta` events never carry usage that is counted.
- **Resumed sessions.** Session totals are subtracted, as today, and the row is `derived`.
- **Engine restart.** At startup, each call that a run left running and that has no row is rebuilt from its stored events as a `partial` row with outcome `interrupted`, under its call key. A second recovery then stores nothing. A run left running already becomes `interrupted` ([lifecycle.md](../lifecycle.md)), so the outcome uses the same word.
- **Sinks.** A row stored once is queued once (`outbox.usage_id` is unique), and its record ID is the same at every offer. Sinks stay idempotent on that ID, as [extensions.md](../extensions.md#usage-sink) already requires.
- **Other sources.** Any later source of usage uses the same call key and the same no-op. That includes a remote A2A agent that reports its own usage, which Inkuna does not record today. Ingesting remote usage gets its own issue.

### Reconciliation

Every grouping that a task's cost offers is a partition of the task's rows: run, step, agent, runtime, and model. So each grouping's integer sums equal the task's total exactly, in µUSD, premium thousandths, and tokens. A seeded property test in `internal/storage` checks this over generated rows. An end-to-end test in `internal/app` replays recorded Claude Code, Codex, and Copilot streams through the fake runtime, covering message deltas, finals, a resumed session, a duplicate store, and a crash-and-recover, and checks the stored totals exactly.

### Public shape

All changes are additive. Nothing is removed or renamed.

- **`domain.Usage`** gains `ReasoningTokens *int` and `PremiumMilli int64`. **`domain.Cost`** gains `Micros` and `EstimatedMicros`. **`domain.UsageRecord`** gains `CallKey`, `Confidence`, `Sources []int64`, and `Baseline int64`. **`domain.CostTotal`** gains `ReportedMicros`, `EstimatedMicros`, and the count of rows by confidence, with `BestMicros()` beside `BestCents()`.
- **`pkg/extension.UsageRecord`** gains `confidence`, `sources`, `baseline` (the baseline row's record ID), `tokens.reasoning`, and `premiumMilli`. **`extension.Cost`** gains `micros` and `estimatedMicros`.
- The view documents carry the same fields. The float `cents` fields stay, derived from the micros, until a later record removes them.
- **`inkunactl usage export`** CSV adds `reasoning_tokens`, `premium_milli`, `confidence`, `sources` (space-separated), `baseline`, `reported_micros`, `estimated_micros`, and `pricing_table_micros` after the existing columns. JSONL is the sink's JSON, as today.
- **`pkg/event.Usage`** is unchanged. It already counts in µUSD.

### Storage

The migration rebuilds the `usage` table with integer `*_micros` and `premium_milli` columns in place of the `real` ones, and adds `reasoning_tokens` (null when not reported), `confidence`, `sources_json`, `baseline_id`, and a unique `call_key`. Existing rows convert rounded half to even, get confidence `legacy`, no sources, and a null `call_key`, which is never unique-checked. The database is backed up before migrating, as every migration already is.

### Left open

- **Reserving cost before a stage starts, budgets over `partial` and unknown rows, and provider billing limits** belong to [ADR-005](README.md#index) (INK-74).
- **Idempotency of writes outside Inkuna** belongs to [ADR-006](README.md#index).
- **Sources for planning calls** and **ingesting remote A2A usage** each get a follow-up issue.
- **Removing the float `cents` fields** waits for a later record, once nothing reads them.

## Consequences

- Totals add up exactly at every level, so budgets, benchmarks, and audits can compare integers and never need a tolerance. A grouping that does not add up is a bug the property test catches.
- A reader can tell a floor from a total: a `partial`, `none`, or `legacy` count beside a sum says it may be low, the way unknown calls already do for cost.
- Each figure can be traced from its row to the run events it was read from, without copying payloads, and without a sink ever receiving one.
- A crash no longer drops the usage of the calls it interrupted, and recovering twice does not count them twice.
- A new runtime means one parser, one row in the field map, and a fixture test. The rules for input, output, and reasoning do not change per provider.
- The cost is one table rebuild and wider records. Readers of `cents` keep working, so the float fields linger until they are retired.
- Go enforces this in `internal/runtime` (the parsers and their fixtures), `internal/storage` (`RecordUsageFor`, the unique `call_key`, and the property test), and `internal/app` (recovery and the end-to-end test).
- Worth revisiting if a provider bills reasoning at a different rate from output, if one reports a cost finer than µUSD that matters to a bill, or if a reader needs confidence per figure.
