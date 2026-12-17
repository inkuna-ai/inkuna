---
title: "ADR-012: The engine on *Local keeps one plan, stores operation IDs with their objects, and logs changes for 7 days"
lastUpdated: 2026-12-17
author: Brandon Manning
tags: [architecture, engine, storage]
status: current
---

# ADR-012: The engine on *Local keeps one plan, stores operation IDs with their objects, and logs changes for 7 days

The issue that needs this decision: #108. It settles what [ADR-010](010-engine-public-types.md) left to the issue that implements `Engine` on `*Local`: the plan document's fields, how operation IDs are stored, and how the streams are served. It amends [ADR-011](011-approvals.md) on which digest an approval binds.

Amended by [ADR-013](013-rerun-plans.md): a rerun's plan is stored as a plan of its own, beside the task's. Amended by [ADR-014](014-desktop-engine-migration.md): `Revise` allows `task.title` edits on a planned task, recomputing its branch in the same transaction.

## Context

`pkg/engine` defines the `Engine` interface ([ADR-010](010-engine-public-types.md), amended by [ADR-011](011-approvals.md)), and `*Local` only opens and closes an engine. Implementing it on `*Local` forces decisions that callers will depend on. Each of them is hard to change once a CLI or another module relies on it:

- **The plan document.** ADR-010 makes the plan a typed summary and a versioned JSON document that a caller edits and sends to `Revise`. Nothing builds that document yet.
- **Where a revision lives.** `Revise` takes the digest the caller edited and returns a new one, so a revision must exist between calls and between processes. The desktop's `ReviseWorkflow` stores nothing: it rebuilds the plan from the stored one and the person's edits on every call, and only the start ever sees the result.
- **Two digests.** ADR-010's plan digest is the SHA-256 of the document's canonical form. The approvals [ADR-011](011-approvals.md) built (#106) digest the workflow alone, as Go's `encoding/json` writes it. A caller would be given one and asked for the other.
- **What a repeat returns.** [ADR-001](001-headless-engine-api.md#retries-and-operation-ids) says a repeat under the same operation ID returns the first outcome, and ADR-010 says how two requests compare and how long an ID is kept. It does not say whether "the outcome" is the answer as first sent or the object it made.
- **Reviews.** A run paused at two review gates has two inbox items, and `ApproveReview` approves the whole pause. `Decisions` lists decisions one by one.
- **`Changes`' retention.** ADR-001 leaves the window to this decision. A cursor must survive a restart if a client is to reconnect from it, and the store is the one thing that does ([ADR-009](009-store-behind-an-interface.md)).

Some things must stay true:

- **Go is the only validator.** A document sent to `Revise` gets exactly the checks the approval screen's edits get.
- **Nothing in `Engine` exposes storage** ([ADR-009](009-store-behind-an-interface.md)). Operation IDs and notices live behind the store's interfaces, with a SQLite implementation and a contract suite each.

## Options

**The plan document.**

- *The task and workflow as stored* (chosen): nothing to keep in step with the domain types. The cost is that a rename in `domain.TaskSpec` or `domain.WorkflowSpec` shows in the document, which `documentVersion` and ADR-010's "fields are not promised" already allow.
- *A curated document* of what a person may edit: a stable shape, but a second model beside the domain types, kept in step by hand.

**Where a revision lives.**

- *The revision becomes the stored plan* (chosen): one place says what the plan is, and the desktop, which rebuilds from the stored plan, keeps working.
- *A revisions table* beside the planned workflow: a history of edits, but two places that say what the plan is.
- *In memory in `*Local`*: no storage, but a CLI that exits between editing and approving starts over.

**Digests.**

- *One digest* (chosen): approvals bind the document digest. Approvals made with the old digest and not yet used no longer match.
- *Both*: nothing pending breaks, but every caller and every record has two digests for one plan.

**What a repeat returns.**

- *The object as it is now* (chosen): a retried `Start` shows the run's current state, which is what a caller recovering from a lost answer needs.
- *The first answer's bytes*: exact, but a stale snapshot of a run that has moved on.

**Reviews.**

- *One decision per gate* (chosen): the same items, with the same IDs, as the inbox.
- *One decision per pause*: simpler for a caller, but its ID matches no inbox item.

**`Changes`' log.**

- *In the store, 7 days* (chosen): cursors survive a restart, and a notice is written with the change it reports, so a crash cannot lose one.
- *In the store, 24 hours*: a smaller table, but a client away overnight reads everything again.
- *In memory*: every cursor expires at a restart, and a notice can be lost between the change and the buffer.

## Decision

**The engine on `*Local` keeps one plan per task, identified by one digest; stores each operation ID with the object it made; and logs a notice of each change in the store, for 7 days.**

### The plan document

Version 1 of the document is a JSON object:

```json
{"documentVersion": 1, "task": {…domain.TaskSpec…}, "workflow": {…domain.WorkflowSpec…}}
```

- Its fields are the task's and the workflow's as Inkuna stores them. None is promised one by one ([ADR-010](010-engine-public-types.md#plans)).
- A document of another `documentVersion` is refused with `invalid`.
- `Revise` applies the checks the approval screen's edits get (`validateApprovalChanges`, `reviseFrom`): only each agent step's agent, runtime, score, and access, and each evaluation step's commands, may change, and, on a task's plan, the task's title ([ADR-014](014-desktop-engine-migration.md#4-desktop-engine-semantics)): Go cleans it and names the planned branch again from it, and stores the task with the plan in the same transaction. Go rebuilds the plan from the stored one and those edits, and returns its rebuild, never the caller's copy.

### One digest

- A plan's digest is the SHA-256, in lower-case hex, of its document's canonical form: object keys sorted by their bytes in UTF-8, no insignificant space, and numbers and strings as `encoding/json` writes them.
- An approval binds that digest: `ApproveRequest.Digest` is `Plan.Digest`, and `Approval.Digest` is the same value. The approval's base digest, which `Start` checks ([ADR-011](011-approvals.md#starting-from-an-approval)), is the stored plan's digest in the same form.
- An approval recorded before this ships, and not yet used, has the old digest. A start from it is refused with `ErrPlanChanged`, and the person approves the plan again.

### Revise stores the plan

- `Revise` replaces the stored plan with Go's rebuild, if and only if the stored plan's digest is still the one the request names. The check and the write are one transaction. Otherwise the result is `ErrPlanChanged`.
- A plan that was approved and started is not revised: a `Revise` of it is refused with `state`. Its next version is a rerun, planned again.
- An approval made before a `Revise` names the old digest, so its start is refused with `ErrPlanChanged`.
- The desktop's edits are unchanged: `ReviseWorkflow` still stores nothing, and **Approve & run** approves what the screen shows, rebuilt from the stored plan.

### Operation IDs

- Each request that changes state is stored under its operation ID with the request's hash ([ADR-010](010-engine-public-types.md#operation-ids)) and what it produced: the ID of the object it made or changed, or the refusal it ended in. An operation that made or changed an object is written in the same transaction as that change, so a request whose outcome was not stored made no object. What a request spent before its object is made, such as `Plan`'s calls to the orchestrator and the task they planned, is not undone.
- **A repeat returns the object as it is now:** `Plan` and `Revise` the plan, `Approve` the approval, `Start`, `Cancel`, and `Resume` the run, and `Decide` the decision. A repeat of a refused request returns the same refusal.
- **What is a refusal:** Go's or a policy's answer that holds until something changes, typed with its code (`invalid`, `state`, `policy`, `approval`), and `ErrPlanChanged` and `ErrNotFound`. Any other error, such as a closed engine, a cancelled context, a database that was busy, a policy that did not decide in time, another request on the same plan or approval still in progress, or a schema version the engine does not read, is a failure: it is not stored, and the same request sent again is tried again. Requests under one operation ID are run one at a time, so a second waits for the first's outcome.
- **How long:** an ID that made or changed an object is kept as long as that object. One that ended in a refusal is kept 7 days. After that, or after the object's history is deleted, the same ID is a new request.

### Reviews

- Each review gate is its own `Decision`, with its inbox item's ID.
- `Decide` with `Review.Approve` on any of them approves the run's pause: every gate it is paused at. The others are answered with the same answer and answerer.
- `Decide` with `Review.Changes` sends the run back to the stages the changes name, as `RequestChanges` does.

### Changes

- A notice log, behind the store's interface, with an engine-wide sequence that is the `Changes` cursor.
- A notice is written in the same transaction as the change it reports:
  - `run.created` with the run's first record;
  - `run.changed` with each move of the run's state or round, where the store records the move (`recordMove`). A step's progress is not a notice: `RunEvents` carries it;
  - `run.deleted` with the deletion of a run's history;
  - `decision.waiting` with an inbox item, and `decision.answered` with its answer or cancellation.
- `config.saved` is written once `inkuna.yaml` has been replaced. The file is not in the store, so this notice alone is written after its change, not with it. A crash between the two loses the notice, and a subscriber that needs certainty reads the configuration again after a reconnect.
- Notices older than 7 days are removed. A cursor older than the oldest kept notice gets `ErrCursorExpired`.
- `Changes` keeps ADR-001's stream rules: stored, then live, with no gap and no repeat; a bounded buffer per subscriber and `ErrSubscriberBehind`; ending the stream frees it at once.

### Left open

| Question | Settled by |
| --- | --- |
| A plan document version 2, and how long version 1 is still read | the change that needs one |
| Whether `Changes` coalesces a burst of notices for one run | [ADR-014](014-desktop-engine-migration.md) (#128, if the desktop needs it) |
| Who may read which notices in a hosted engine | ADR-002 |

## Consequences

**Easier:**

- A caller holds one digest per version of a plan, from `Plan` through `Revise`, `Approve`, and `Start`.
- A CLI can plan in one process and approve and start in another: the revision is stored.
- A client recovering from a lost answer retries and sees the object's current state.
- A client away for less than 7 days reconnects from its cursor and misses nothing, across restarts of the engine.

**Harder:**

- Approvals pending when this ships are approved again.
- Every write of a run's state, round, or inbox item also writes a notice. The log grows with activity and is trimmed to 7 days.
- A rename in the domain types changes the document a caller sees. A caller that depends on a field does so at its own risk, as ADR-010 says.

**What must stay true, and where Go checks it:**

| Guarantee | Checked by |
| --- | --- |
| The document's canonical digest is the one approvals bind | a test that approves through `*Local` with `Plan.Digest` and starts from it |
| `Revise` from a stale digest changes nothing and returns `ErrPlanChanged` | a contract test with two revisions from one digest |
| A repeat returns the object as it is now; a different request under the same ID is `ErrOperationConflict`; a refusal is kept 7 days | the operation-ID contract suite, and a contract test per operation |
| Approving one review gate answers every gate of the pause | a contract test with a run paused at two gates |
| A notice is written with its change, and a cursor older than 7 days is refused | the notice log's contract suite, with a fake clock |

**Worth revisiting** if a caller needs a plan's edit history, if the log's size matters for a busy engine, or if a hosted engine needs notices for objects other than runs, decisions, and the configuration.
