---
title: "ADR-010: The engine's public types: plans as a summary and a document, typed IDs, one Decide"
lastUpdated: 2026-12-17
author: Brandon Manning
tags: [architecture, engine]
status: current
---

# ADR-010: The engine's public types: plans as a summary and a document, typed IDs, one Decide

The issue that needs this decision: #92.

Amended by [ADR-011](011-approvals.md): the `Engine` also has `Approve`, and `Start` names an approval rather than a plan and its digest. [ADR-012](012-engine-on-local.md) settles the plan document's fields, how operation IDs are stored and what a repeat returns, and how long `Changes` keeps notices.

## Context

[ADR-001](001-headless-engine-api.md) put the engine in `pkg/engine` behind an `Engine` interface, and settled who owns an engine, how operation IDs make a retry safe, the two event streams, and the compatibility rules. It left the method list provisional, along with the request, result, and error types, the cursors, and how two requests compare under one operation ID. The issue that defines the public types was to walk each caller's workflow before fixing them. [ADR-009](009-store-behind-an-interface.md) has since put the run event envelope in `pkg/event`, which `RunEvents` serves.

The callers are the CLI, the desktop app, and a client of an engine in another process. Each of them plans a task, lets a person look at and edit the plan, starts it, follows it, answers what it waits on, and cancels or resumes it. [engine-api.md](../engine-api.md) walks those workflows through the types below.

Some things constrain the shape:

- **A plan is large.** It is a task and a workflow, and each step has about twenty fields: agent, runtime, model, permission, allowed paths, budgets, commands, MCP servers, and more. The desktop lets a person edit any of them before approving, and Go checks every edit (`ValidateWorkflow`).
- **An approval must hold for what was approved.** A later issue binds each approval to the exact plan, run, and stage it was given for. Starting a plan therefore has to name the version the person saw.
- **What the engine waits on comes in several kinds.** A worker's question, a stage's question, a permission, a sign-in to an MCP server, a paused check, and a review. Each is answered differently. `pkg/event` already names them (`GateKind`).
- **The public types name no `internal/` type** (`pkg/inkuna/publicapi_test.go`).

## Options

**For the plan:**

1. **A typed summary and a plan document.** The summary is typed API: the plan's ID, the digest of its canonical form, its title and project, and each stage's ID, title, kind, agent, runtime, permission, and dependencies. The whole plan is also a versioned JSON document, which a caller edits and sends back. Go validates every edit, and the document's fields are not promised one by one.
2. **A fully typed plan.** Every task and step field is a public type. Edits are typed, but around thirty fields become versioned API, and each change to a step's shape is a breaking release.
3. **A summary and typed edits.** Revise takes a list of edits: set a stage's agent, remove a stage, change a permission. This is the smallest surface, but the desktop's editor cannot be expressed until every kind of edit exists.

**For what the engine waits on:**

1. **One `Decide` verb**, which answers any item `Decisions` lists, with an answer of the item's kind.
2. **A verb per kind**, as the desktop's bindings are today. Each new kind of decision adds a method to `Engine`, which is a breaking change.

## Decision

**A plan is a typed summary and a document, IDs are typed strings, and one `Decide` answers every decision.**

### The methods

```go
type Engine interface {
	Plan(ctx context.Context, request PlanRequest) (Plan, error)
	Revise(ctx context.Context, request ReviseRequest) (Plan, error)
	Start(ctx context.Context, request StartRequest) (Run, error)
	Run(ctx context.Context, id RunID) (Run, error)
	Runs(ctx context.Context, query RunQuery) (RunPage, error)
	RunEvents(ctx context.Context, id RunID, after Cursor) (EventStream, error)
	Changes(ctx context.Context, query ChangeQuery, after Cursor) (ChangeStream, error)
	Decisions(ctx context.Context, query DecisionQuery) ([]Decision, error)
	Decide(ctx context.Context, request DecideRequest) (Decision, error)
	Cancel(ctx context.Context, request CancelRequest) (Run, error)
	Resume(ctx context.Context, request ResumeRequest) (Run, error)
}
```

Plan, Revise, Start, Decide, Cancel, and Resume change state or spend money, so each request carries an `OperationID` ([Operation IDs](#operation-ids)). The rest read.

**Not in `Engine`:**

- **Rerun.** A rerun is a `Plan` request with `From` naming the earlier run, then `Start`, so an approval covers it like any plan.
- **On `*Local`, because they only mean something on this machine or belong to its owner:**
  - `Close`;
  - deleting history;
  - editing `inkuna.yaml` and definitions;
  - a run's worktree, its diff, and its timeline with content.

  `(*Local).Timeline` serves the content the run event envelope leaves out ([ADR-009](009-store-behind-an-interface.md#redaction)): each event's summary as the view shows it, by the event's sequence. Since #132 it reads a page at a time after a cursor, `Timeline(ctx, run, after, limit)`, and returns a `Timeline` of `TimelineEntry{Event Cursor, Summary string}` with the cursor `RunEvents` gives the same event; the run's own moves have no content and no entry. Who may delete history in a shared store is ADR-002's question.

### IDs

- **Typed, opaque strings:** `RunID`, `PlanID`, `DecisionID`, `ProjectID`, `TaskID`, and `Cursor`. A caller compares and stores them, and never parses them, so the engine can change how it makes them.
- **An `OperationID` is chosen by the caller:** 1 to 128 characters of ASCII letters, digits, and `. _ : -`. Any other operation ID is refused before anything is done. A UUID or `cli:<host>:<n>` both fit.

### Plans

```go
type Plan struct {
	SchemaVersion int
	ID            PlanID
	Digest        string // of the canonical document
	Project       ProjectID
	Task          TaskID
	Title         string
	From          RunID // the run a rerun is planned from, if any
	Rule          string
	Stages        []Stage
	Notes         []string    // Inkuna's own notes on the plan
	Cost          event.Usage // what planning spent
	Document      json.RawMessage
}

type Stage struct {
	ID, Title, Agent, Runtime, Model string
	Kind, Permission                 string
	DependsOn                        []string
}
```

- **The document is the whole plan:** the task and the workflow, as a JSON object with its own `documentVersion`. A caller may edit any part of it and send it to `Revise`. Its fields are not public API one by one: the engine refuses a document it cannot read or validate, with the reason.
- **The digest names a version of the plan.** It is the SHA-256 of the canonical form of the document: keys sorted, no insignificant space.
  - `Revise` takes the plan's ID, the digest the caller edited, and the new document. It returns the plan under the same ID with a new digest.
  - A `Revise` from a digest that is no longer the plan's current one returns `ErrPlanChanged`, so two editors cannot overwrite each other.
- **`Start` names the plan by ID and digest.** A digest that is not the plan's current one returns `ErrPlanChanged`. A started plan cannot be revised or started again: a second `Start` returns the refusal, or, with the same operation ID, the first run.
- **A rerun.** `PlanRequest.From` names a run that stopped. The plan starts as that run's plan. `StartRequest.Resume` then says whether the run goes on where it stopped or starts over, and, as the desktop's resume does, which uncommitted paths the person saw and whether to discard them.

### Runs

```go
type Run struct {
	SchemaVersion        int
	ID                   RunID
	Plan                 PlanID
	Digest               string
	Project              ProjectID
	Task                 TaskID
	Title                string
	State                RunState // queued, running, waiting, reviewing, cancelling,
	//                               completed, failed, cancelled, interrupted
	Round                int
	Waiting              []DecisionID
	Branch               string
	StartedAt, FinishedAt time.Time
	Cost                 event.Usage
	LastEvent            Cursor // where RunEvents is up to
}
```

- **`State` is a closed set.** A state a build does not know changes `SchemaVersion`. A reader acts on a run's state, so an open set would let it act on one it misreads.
- **`Runs` pages by cursor.** A `RunQuery` filters by project, task, and states, newest first. A `RunPage` carries `Next`, which is empty after the last page.
- **No local paths.** The worktree and other local details are on `*Local`.

### Events and changes

- **`RunEvents` streams `pkg/event.Event`.** Its cursor stands for the event's run-wide sequence.
- **`Changes` streams a `Change`:** a kind, the object's ID, the project, and a time. The kinds are `run.created`, `run.changed`, `run.deleted`, `decision.waiting`, `decision.answered`, and `config.saved`. It is an open set: a reader reads an object it is told of again through `Run` or `Decisions`. Its cursor stands for an engine-wide sequence, kept for 7 days.
- **Both streams keep ADR-001's rules.** Events are stored, then sent live, with no gap and no repeat. A subscriber that falls behind gets `ErrSubscriberBehind` and the last cursor it was given. An expired cursor gets `ErrCursorExpired`. Cancelling the context or calling `Close` frees the stream.

```go
type EventStream interface {
	Next(ctx context.Context) (event.Event, error) // io.EOF once the run ended and all is sent
	Cursor() Cursor
	Close() error
}
```

`ChangeStream` is the same, over `Change`. `RunEvents` ends with `io.EOF` once the run has ended and every event has been sent. `Changes` does not end.

### Decisions

```go
type Decision struct {
	SchemaVersion int
	ID            DecisionID
	Run           RunID
	Stage         string
	Round         int
	Kind          event.GateKind // input, permission, sign-in, check, review
	State         DecisionState  // pending, answered, cancelled
	AskedBy       string
	Question      string
	Options       []string
	Asks          []string // the commands or tools a permission asks for
	Target        string   // review: the stage a reply's changes go to (added in #129)
	Verdict       event.Verdict // once answered
}

type DecideRequest struct {
	SchemaVersion int
	OperationID   OperationID
	Decision      DecisionID
	Text          string     // input; check (one of Options)
	Allow         *bool      // permission, sign-in
	Review        *Review    // review: approve, or the changes to make
}
```

- **A decision is an inbox item, with its question.** The engine's callers are trusted ([ADR-001](001-headless-engine-api.md#authorization-and-secrets)), and the person answering needs to read what was asked. That is the difference from the run event envelope, which carries the decision's facts only.
- **Decide checks the answer against the kind.** An answer of the wrong kind, or none, is refused with the reason. So is an answer to a decision that is no longer pending, unless it repeats an operation ID.
- **A review answer** either approves, or names the changes to make: per stage, the text of each item.
- **Policies are asked as the desktop asks them** (`permission.grant`, `review.approve`, and the rest). A refusal carries the policy's reason.
- **Resume stays its own verb.** It answers no pending decision: the run stopped.

### Operation IDs

ADR-001 decided that a repeat with the same `OperationID` returns the first outcome. This record settles how two requests compare:

- **Same request:** the canonical JSON of the request, without its `SchemaVersion` and `OperationID`, has the same SHA-256 as the first. The engine stores that hash with the outcome.
- **Different request:** any other hash under the same ID returns `ErrOperationConflict`. A field the caller left out is compared as left out, so a retry from a newer client that sets a new field conflicts. That is safer than guessing which fields matter.
- **Kept:**
  - an operation that made an object (a plan, a run, a decision's answer) is kept as long as that object;
  - one that made nothing, because it was refused or failed, is kept for 7 days. A retry after that is a new request.

### Errors

Errors are `pkg/engine` values that `errors.Is` and `errors.As` match:

- **Sentinels:**
  - `ErrNotFound`, `ErrClosed`, and `ErrDataDirInUse`;
  - `ErrOperationConflict`, `ErrSubscriberBehind`, `ErrCursorExpired`, and `ErrPlanChanged`.
- **`*Refusal`**, which Go or a policy gives:
  - `Code` is one of `invalid` (the request or document), `state` (not now, as a run that is not stopped cannot resume), `policy`, `approval` (the plan changed under an approval, as a server's digest does), and `budget`. It is an open set: a reader that does not know one shows `Reason`.
  - `Reason` is what the desktop shows a person, in Inkuna's wording.
  - `Policy` names the policy that refused, if one did.

An error never wraps an `internal/` type in a way a caller could match.

### Versions

- **Every request and result carries `SchemaVersion`, which is 1.** A request that leaves it 0 means the engine's current version. One the engine does not know is refused.
- **The plan document has its own `documentVersion`,** so the document can change without changing the requests that carry it.
- **ADR-001's compatibility rules stand.** Adding an optional field or a value to an open set keeps the version. Anything else is breaking, and is called out while the module is v0.

### Left open

| Question | Settled by |
| --- | --- |
| The plan document's fields, and how the desktop's editor maps to them | the code issue (#93), from `domain.TaskSpec` and `domain.WorkflowSpec` |
| How `*Local` stores operation IDs and serves the streams | the issue that implements `Engine` on `*Local` |
| Binding each approval to the plan's digest, the policy's hash, and the person | the issue that binds approvals, which `Start`'s digest makes possible |
| Who may read and decide what, in a hosted engine | ADR-002, or a record it names |
| The wire format of a client of a remote engine | the issue that builds one |

## Consequences

**Easier:**

- Every caller drives runs with the same eleven methods, and a remote client is an implementation of `Engine`.
- A plan can be edited in full without making each of its fields public API, and an edit is checked in one place.
- An approval names what it approved, by digest.
- A new kind of decision is a new `GateKind` and a new answer field, not a new method.

**Harder:**

- **The document is the plan's real shape.** A caller that edits fields in it depends on fields the API does not promise. A change to the document bumps `documentVersion`, and the engine refuses a document from a version it no longer reads.
- **Every request needs a canonical form** to hash for its operation ID, and a client must not send fields it means to change between retries.
- **`*Local` must store operation IDs with what they produced,** in the same transaction.

**What later work must keep true, and where Go enforces it:**

| Rule | Where Go enforces it |
| --- | --- |
| `pkg/engine` names no `internal/` type | `pkg/inkuna/publicapi_test.go` |
| Every request and result has `SchemaVersion` and round-trips through JSON | a test in `pkg/engine` over every exported request and result type |
| An `OperationID` outside its form is refused | `OperationID.Validate` and its test |
| Errors match with `errors.Is` and `errors.As` | a test in `pkg/engine` |
| `*Local` implements `Engine` | a compile-time assertion, in the issue that implements it |
| A start names the plan's current digest | a contract test, in the issue that implements it |
