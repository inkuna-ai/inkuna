---
title: Architecture decision records
lastUpdated: 2026-12-23
author: Brandon Manning
tags: [docs, architecture]
status: current
---

# Architecture decision records

Some decisions are expensive to undo once code depends on them: a public API's name and its compatibility promise, a state machine that records are stored in, a schema other programs read. An architecture decision record (ADR) writes one such decision down before that code is merged: the problem, the options weighed, what was chosen, and what it costs. The design docs, such as [architecture.md](../architecture.md), describe how Inkuna works today. A record says why it was built that way and what must stay true, so a later change can tell a deliberate constraint from an accident.

## When to write one

Write a record when a change makes a decision that later work will build on and that would be costly to reverse, such as:

- a name, format, or protocol that something outside the package depends on: the headless API, an event or telemetry schema, a file format Inkuna reads;
- a lifecycle or state machine whose states are stored or recovered;
- a trust boundary, or what a component is allowed to do;
- a guarantee about failure, ordering, idempotency, or cost.

A decision that one package can change on its own later does not need a record. Its design doc is enough.

The record is written in the issue that needs the decision, and merged before or with the first code that depends on it. A pull request that implements a recorded decision names the record.

## Writing one

1. Copy [template.md](template.md) to `docs/adr/NNN-short-title.md`, where `NNN` is the next free number in the [index](#index), with three digits.
2. Fill in every section. Keep it short: a page is usually enough. Name the packages and types the decision constrains, and the test or check in Go that enforces it, if there is one.
3. Set `status: draft` while it is being discussed, and `status: current` when it is accepted, in the pull request that merges it.
4. Add it to the index below.

`internal/docs/self_test.go` checks each record's frontmatter, file name, and title, and that the index lists it.

## Changing a decision

An accepted record is not rewritten. To change a decision, write a new record that says which one it replaces. Then set the old record's status to `deprecated` and add a line under its title: `Superseded by [ADR-NNN](NNN-short-title.md).` Fixing a typo or a broken link in place is fine.

```mermaid
stateDiagram-v2
    [*] --> draft: proposed in the issue that needs it
    draft --> current: accepted and merged
    draft --> [*]: dropped before merging
    current --> deprecated: a later record supersedes it
```

The frontmatter `status` is the docs contract's ([docs-index.md](../docs-index.md#frontmatter-contract)): `draft` is a proposed record, `current` an accepted one, and `deprecated` one that has been superseded.

## Linking

Records are not published on docs.inkuna.ai, which builds only the top level of `docs/`. A record links to design docs with relative links (`../architecture.md`). A design doc links to a record by its GitHub URL, `https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/NNN-short-title.md`, so the published page has no broken link.

## Index

| ADR | Decision | Status |
| --- | --- | --- |
| [ADR-001](001-headless-engine-api.md) | A headless engine in `pkg/engine`, behind a small `Engine` interface | current |
| [ADR-002](002-foreground-cli-runs.md) | A run started from `inkunactl` is owned by the foreground process, which can pause it at a review gate | current |
| [ADR-007](007-run-event-envelope.md) | Run events are a facts-only envelope in `pkg/event`, numbered per run | deprecated |
| [ADR-009](009-store-behind-an-interface.md) | The store sits behind an interface, and the run event log is its first part | current |
| [ADR-010](010-engine-public-types.md) | The engine's public types: plans as a summary and a document, typed IDs, one Decide | current |
| [ADR-011](011-approvals.md) | An approval is its own step, bound to the plan, the policy, and the person | current |
| [ADR-012](012-engine-on-local.md) | The engine on `*Local` keeps one plan, stores operation IDs with their objects, and logs changes for 7 days | current |
| [ADR-013](013-rerun-plans.md) | A rerun's plan is stored as its own plan, and its approval may resume the run in place | current |
| [ADR-014](014-desktop-engine-migration.md) | The desktop binds `internal/desktop` over `pkg/engine`, opens `*Local` in `OnStartup`, and drops `internal/app.Service` | current |
| [ADR-015](015-view-documents.md) | The screens the desktop reads and edits are versioned view documents on `*Local` | current |
| [ADR-017](017-cli-output-exit-codes-noninteractive.md) | CLI JSON output envelope, JSONL event stream, exit codes, and noninteractive approval inputs | current |
| [ADR-018](018-normalized-usage.md) | Usage is normalized into exact integer units (µUSD), with a confidence, its sources, and one row per call | current |
| [ADR-019](019-sink-delivery.md) | Sinks get records at least once, in order, with dead letters, from a bounded outbox kept for a set time, and an event sink receives the envelope | current |
| [ADR-020](020-opentelemetry-export.md) | OpenTelemetry export is an extension on the official SDK, built from what sinks receive | current |
| [ADR-021](021-run-limits.md) | A run stops at its limits for active time, model calls, and estimated cost, set in `inkuna.yaml` for every run or for one project | current |
| [ADR-022](022-run-manifest.md) | A run's time splits into parts that add up, and a run manifest ties its result to a configuration and a patch | current |

Numbers already set aside for decisions that upcoming work needs, so they keep their order whichever is written first:

| ADR | Decision |
| --- | --- |
| 003 | Scheduler failure and cancellation semantics, and resource locks |
| 004 | Strict isolation backend, supported platforms, and trust model |
| 005 | Cost reservation, unknown usage, and provider billing limits |
| 006 | Run state machine, recovery boundaries, and external idempotency |
| 008 | Benchmark protocol freeze, safety requirements, and decision thresholds |
| 016 | Serving an engine: transport, host authentication, and which runs each caller may read (set aside by ADR-002) |

When a set-aside record is written, it moves to the index. The next new number is 023.
