---
title: "ADR-001: A headless engine in pkg/engine, behind a small Engine interface"
lastUpdated: 2026-12-18
author: Brandon Manning
tags: [architecture, engine, extensions]
status: current
---

# ADR-001: A headless engine in pkg/engine, behind a small Engine interface

The issue that needs this decision: #68.

## Context

Nothing can plan or run a workflow without the desktop window. `pkg/inkuna.Run` builds `internal/app.Service` and passes it to `wails.Run` in the same call, and the service depends on the window in several ways ([lifecycle.md](../lifecycle.md)):

- it sends change events only when Wails started it;
- three of its bindings open native dialogs;
- `internal/app` imports the Wails runtime;
- it keeps a startup error for the view to show, rather than returning it.

`inkunactl` and the offline fixture already drive a `Service` without a window. They get no events, though, and they reach it through `internal/`, which another module cannot import.

The engine is about to be extracted, and its public requests, results, and errors defined. Before that, we need to settle:

- where the engine lives;
- who owns it;
- what it promises its callers;
- how it relates to the extension points that already exist ([extensions.md](../extensions.md)).

The answers constrain every later caller: the desktop app, `inkunactl`, a module that embeds Inkuna, and a process that hosts the engine for others.

Several things are already true and stay true:

- **`pkg/` names no `internal/` type.** `pkg/inkuna/publicapi_test.go` enforces it.
- **Go is the only validator.** An extension can only refuse ([architecture.md](../architecture.md#trust-boundaries)).
- **Run state is local.** It lives in SQLite on the machine that runs the work, and records leave only through the sinks ([extensions.md](../extensions.md#storage)).
- **The safety rules stand.** No shell, no push without approval, and no provider permission bypass (`SECURITY.md`).

## Options

**1. A concrete type only.** `engine.Open` returns `*engine.Engine`.

- Adding a method never breaks anyone.
- No other implementation can exist. A caller that wants a fake defines its own interface.
- An engine in another process would need its own client type, and callers would have to switch to it.

**2. An interface only.** `engine.Open` returns `Engine`, and the implementation is unexported.

- A fake, a wrapper, or a client for an engine in another process can all implement it.
- Methods that only make sense in this process have nowhere to go: the data directory, editing `inkuna.yaml`, removing a worktree, and shutting the engine down.
- Adding any method breaks every outside implementation.

**3. Both.** An `Engine` interface holds the operations every engine shares, and a concrete `*engine.Local` implements it and carries the rest.

- Callers that only drive runs depend on `Engine`, so a local engine and a remote one are interchangeable for them.
- Local-only methods grow on `*Local` without breaking anyone.
- The cost is a rule that has to be kept: which operations belong in `Engine`.

**4. Grow `pkg/inkuna` instead of adding a package.**

- One package fewer.
- The headless API would sit in the package that imports Wails, so it could not be checked for having no GUI dependency.

## Decision

**Option 3.** The engine lives in `pkg/engine`. It exports an `Engine` interface and a concrete `*Local` that implements it.

What this record settles:

- the package;
- the split between `Engine` and `*Local`;
- who owns an engine's lifetime;
- the guarantees below: operation IDs, events, errors, compatibility, and authorization.

The method list is provisional. The issue that defines the public types walks through each caller's whole workflow before the list is fixed:

- planning, starting, pausing at a gate, deciding, and resuming;
- the CLI;
- the desktop;
- a client of a remote engine.

### What belongs in Engine

An operation goes in `Engine` only when it means the same thing to an engine in this process and to a client of one in another. Concretely, it:

- takes a `context.Context`;
- takes and returns only `pkg/engine` values that can be serialized;
- names runs, decisions, and other objects by IDs that stay the same across restarts;
- returns nothing the caller must open on this machine, such as a file handle or a worktree path;
- does not control the lifetime of an engine or of a connection to one;
- carries an operation ID if it changes state or spends money ([Retries](#retries-and-operation-ids)).

An operation that fails any of these goes on `*Local`, or on a client's own type. The current sketch follows. It is illustrative, not the final list:

```go
package engine

type Engine interface {
	Plan(ctx context.Context, request PlanRequest) (Plan, error)
	Start(ctx context.Context, request StartRequest) (Run, error)
	Run(ctx context.Context, id RunID) (Run, error)
	Runs(ctx context.Context, query RunQuery) ([]Run, error)
	RunEvents(ctx context.Context, id RunID, after Cursor) (EventStream, error)
	Changes(ctx context.Context, query ChangeQuery, after Cursor) (ChangeStream, error)
	Decide(ctx context.Context, request DecisionRequest) (Decision, error)
	Cancel(ctx context.Context, request CancelRequest) (Run, error)
	Resume(ctx context.Context, request ResumeRequest) (Run, error)
}

// Open starts the engine on a data directory in this process.
func Open(ctx context.Context, options Options) (*Local, error)

// Close shuts down the engine that Open started. Only its owner calls it.
func (local *Local) Close(ctx context.Context) error

var _ Engine = (*Local)(nil)
```

`Options` carries what `pkg/inkuna.Options` carries today, without the view: `DataDir`, `Product`, and `Extensions`. It gains a field only when an embedding caller needs one.

### Ownership and lifecycle

- **Only the process that opened an engine shuts it down.** `Close` is on `*Local`, not on `Engine`.
  - A client of a remote engine closes its own connection, through a method on its own type. That never stops the engine or anyone else's runs.
  - Stopping a hosted engine is its host's decision, and ADR-002 says who that is.
- **`Open` does what `app.New` and `Service.Startup` do today, and returns the error.**
  - That is: register extensions, load the configuration, take the data directory lock, end workers a crash left running, open and migrate the store, mark interrupted runs, and start the sinks and the bus.
  - No engine is ever half started.
- **`Close` does what `Shutdown` does, in the same order** ([lifecycle.md](../lifecycle.md#shutdown)).
  - It returns only once every child process the engine started has ended.
  - Calling it twice is safe. After it, every operation returns `ErrClosed`.
- **The engine owns its lifetime context.**
  - `Open`'s context bounds opening only. The engine's own context is cancelled at `Close`.
  - No context doubles as a "has a window" flag.
- **One engine owns a data directory, and the data directory lock enforces it.**
  - A second `Open` on the same directory, in this process or another, returns `ErrDataDirInUse`.
  - Before `pkg/engine` is first tagged, every process that writes `inkuna.db` takes that lock or goes through an engine.
  - Opening the store migrates its schema, so a command that only reads history still takes the lock, or opens the store without migrating it.

### Retries and operation IDs

A caller can lose the answer to a request that succeeded: the connection drops after `Start` began a run but before the run ID arrived. Retrying must not start a second run. The same is true of a decision, a cancellation, a resume, and a plan, which spends money on a model call.

**Every request that changes state or spends money carries an `OperationID` the caller chooses.** The engine handles a repeat like this:

- **Recorded with the result.** The engine stores the ID with the outcome, in the same transaction as the change it made.
- **Same ID, same request.** A repeat returns the first outcome, including the first error, and does nothing again.
- **Same ID, different request.** It returns `ErrOperationConflict`. The public types define how two requests compare, for example a hash of the canonical request stored with the ID, so that a retry never conflicts with itself over a field the caller does not set, such as a schema version.
- **Survives a restart.** IDs are kept as long as the objects they produced, so a caller can retry after the engine restarted.

To recover from an uncertain result, the caller sends the same request with the same `OperationID`. That is both the retry and the lookup, so there is no second call to get wrong.

How long IDs are kept after their run is deleted, and what an ID looks like, are settled with the public types. ADR-006 settles idempotency toward systems outside Inkuna, such as a tracker write that may already have happened. This record covers only requests to the engine.

### Events

There are two streams. Both are read through a cursor, and neither depends on Wails.

| Stream | What it carries | Cursor | How long a cursor is valid |
| --- | --- | --- | --- |
| `RunEvents` | every event of one run, in its timeline order | the event's number in the run's timeline | as long as the run's history is kept |
| `Changes` | a notice for each change across the engine: a run created, changed, or deleted; a decision waiting or answered; the configuration saved | an engine-wide sequence | a retention window, settled with the public types |

A notice says what changed and names it by ID. The caller reads the details through `Run` or `Runs`, as the desktop view does today. `ChangeQuery` filters by kind and by project. The desktop's seven change events ([lifecycle.md](../lifecycle.md#events)) become a subscriber to `Changes`. They are the view's contract, not the engine's.

Both streams follow these rules:

- **Stored, then live, with no gap and no repeat.** A stream starts live delivery before it reads what is stored after the cursor. It then sends each event once, in order, by sequence number.
- **A slow subscriber never holds up the engine.** Each subscription has a bounded buffer. When the buffer is full, the stream ends with `ErrSubscriberBehind` and the last cursor it delivered. The caller resubscribes from that cursor. Nothing is dropped silently.
- **An expired cursor is an error, not an empty stream.**
  - A cursor older than `Changes`' retention returns `ErrCursorExpired`. The caller re-reads the state it needs and subscribes from now.
  - A run whose history was deleted returns `ErrNotFound` from `RunEvents`.
- **Ending a stream frees it at once.** Cancelling the context passed to `RunEvents` or `Changes`, or closing the stream, ends the subscription and releases its buffer. An abandoned stream does not linger until its buffer fills.
- **Order holds within a stream only.** There is no order between the two streams, or between two runs.

The payload of a run event is the versioned envelope from ADR-007. Until then, the engine publishes no payload it would have to change.

### Errors

Errors are values from `pkg/engine` that `errors.Is` and `errors.As` can test. They never wrap an `internal/` type in a way a caller could rely on. When Go or a policy refuses an operation, the error carries the reason the person would see in the app. The full set is defined with the public types. It includes at least:

- `ErrNotFound`, `ErrClosed`, `ErrDataDirInUse`;
- `ErrOperationConflict`, `ErrSubscriberBehind`, `ErrCursorExpired`;
- a refusal type that carries the reason.

### Authorization and secrets

**The API is for trusted callers.** `pkg/engine` serves code that already acts with the authority of the person whose data directory it is: the desktop app, `inkunactl`, a test, or a module that embeds Inkuna. `Engine` itself does no authentication and no access control. Any caller holding one can read every run and event it serves.

**Decisions inside the engine use the existing points.**

- `IdentityProvider` says who is acting.
- `Policy` can refuse at the decision points the app already has: `plan.approve`, `review.approve`, `permission.grant`, and the rest.
- `SecretStore` stands in for the keychain.

There is no separate `Authorizer` or `SecretProvider`. A headless host that has no keychain supplies secrets through the environment or a registered `SecretStore`.

**Host authentication and access control are a separate question.** They cover who may connect to a hosted engine, and which runs and events that caller may read. `Policy` does not answer them. No engine is served beyond its own process until a later record decides them: ADR-002, or one it names.

When that record exists, it must keep one rule. A layer in front of an engine may refuse more, but it never replaces the engine's decisions. Every decision Go and the policies make is still made, and recorded, inside the engine.

### What stays out of the engine

- **Native dialogs.** `ChooseDirectory`, `SaveCSV`, and `SaveCheckLog` move to the desktop adapter, which passes the engine a path.
- **Desktop-only pieces.** The single-instance lock, bringing a window forward, the frontend assets, the Dock icon, and `Bind` stay in `pkg/inkuna`.
- **Wails.** Nothing under `pkg/engine` imports Wails, directly or through `internal/`.

### The desktop app

`pkg/inkuna.Run` keeps its signature and behaviour. It becomes the desktop adapter: it opens a `*Local`, binds the service behind it, and closes it on quit, until the desktop moves onto `Engine` itself. That move comes last, and it changes nothing a person sees. (Done: [ADR-014](014-desktop-engine-migration.md) moved the desktop onto `Engine` and `*Local` through `internal/desktop`, and since #141 `Run` binds no part of the service.)

### Compatibility

- **The v0 rule applies to `pkg/engine` as it does to `pkg/extension`.** While the module is `v0`, a breaking change is allowed, and the release notes call it out ([extensions.md](../extensions.md#stability)).
- **What counts as breaking:**
  - Adding a method to `Engine` is breaking, because it breaks every outside implementation. So is changing or removing anything exported.
  - Adding a method to `*Local`, a field to a request or result, or a new optional interface is not. An optional interface is one an implementation may satisfy and a caller checks for, as `http.Flusher` works.
- **Results and events carry a `SchemaVersion`.** A request may carry one, and an engine refuses a version it does not know rather than misreading it.
- **CI compares the API with the last release.** A check compares the exported API of `pkg/...` with the last release tag. It fails on an incompatible change that is not acknowledged, and the issue that adds it settles how a deliberate break is acknowledged. It covers `pkg/extension` and `pkg/inkuna` as well as `pkg/engine`, and it is in place before `pkg/engine` is first tagged.

### Storage

Superseded by [ADR-009](009-store-behind-an-interface.md), which puts the store behind an interface and lets another database be the real store.

**Records only.**

- Another module can store the records it receives through the sinks, and may need more kinds of record than audit events and usage to show a run.
- Run state stays in SQLite on the machine that runs the work.
- The store is not an extension point for now.
- Nothing in `Engine` exposes a storage handle or a storage type, so the store can change behind `Engine` without breaking a caller.

Making the store pluggable is left to its own record ([Left open](#left-open)).

### Runtimes

**Another module may provide a model runtime**, through a new, narrow `pkg/extension` interface that a `Registrar` method registers.

- **Not `runtime.AgentRuntime`.** That stays internal, because it carries the whole event model.
- **Public types only.** The interface takes and returns only public types: what to send the model, and the handoff and usage that come back.
- **Go keeps control.** Permissions, allowed paths, approvals, routing, limits, cancellation, and usage accounting work as they do for every other runtime.
- **Read-only stages first, such as planning and review.** A runtime that edits files or runs commands does so only through tools Inkuna provides and checks.
- **Not needed for headless.** The headless engine does not depend on this point, and it does not wait for it.

The interface's shape is settled in its own issue. Until it is built, [extensions.md](../extensions.md#later-points) still lists runtimes as having no extension point.

### Order of the work

1. Settle the public types, walking every caller's workflow, and fix the `Engine` method list.
2. Extract `*Local` with lifecycle tests: open, close, a second owner refused, and no orphaned child.
3. Move one headless caller onto it. The `inkunactl` commands that read history are the natural first: today they open and migrate `inkuna.db` without the data directory lock ([lifecycle.md](../lifecycle.md#storage-ownership)).
4. Move the desktop onto it.

Runtime support follows separately.

### Left open

| Question | Settled by |
| --- | --- |
| The final `Engine` method list, the request, result, and error types, the `Cursor` shapes, how two requests compare under one operation ID, how a stream is closed, how long operation IDs and `Changes` are kept | the issue that defines the engine's public types |
| A foreground process or a long-running service, and who owns the engine's lifetime when it is hosted | [ADR-002](002-foreground-cli-runs.md) |
| Host authentication and access control: who may connect, and what each caller may read | ADR-016, which [ADR-002](002-foreground-cli-runs.md) names, before any engine is served beyond its process |
| The run state machine, recovery, and idempotency toward outside systems | ADR-006 |
| The event envelope | ADR-007 |
| The runtime interface | its own issue |
| Configuration and definition edits, and the read-only queries the view uses: on `*Local`, or in `Engine` | [ADR-014](014-desktop-engine-migration.md) |
| Whether the store becomes an extension point, and what that would make public | [ADR-009](009-store-behind-an-interface.md) |

## Consequences

**Easier:**

- A caller that drives runs works against `Engine`, and does not care whether the engine is in its own process. That includes a CLI, a test, and a client of a hosted engine.
- A retry after a lost answer is always safe.
- A headless binary needs no GUI libraries.
- Events reach every caller, and a caller can find runs it did not start.

**Harder:**

- `Engine` grows only on purpose. An operation that seems to belong there costs a breaking release, so most features land on `*Local` first.
- Every value that crosses `Engine` is a public, versioned type, converted from `internal/` at the boundary, as `pkg/extension`'s are.
- Every state change records its operation ID in the same transaction.

**What later work must keep true, and where Go will enforce it:**

| Rule | Where Go enforces it |
| --- | --- |
| `pkg/` names no `internal/` type | `pkg/inkuna/publicapi_test.go`, which already checks every package under `pkg/`, `pkg/engine` included |
| `pkg/engine` does not import Wails | a dependency-graph test added when the engine is extracted |
| `*Local` implements `Engine` | the compile-time assertion above |
| One engine per data directory | the data directory lock, and a test that a second `Open` gets `ErrDataDirInUse` |
| `Close` leaves no child process running | a shutdown test with fake runtimes. The commands that bypass `internal/proc` today ([lifecycle.md](../lifecycle.md#child-processes)) move onto it first. |
| A repeated operation acts once | a test that repeats each state-changing request, before and after a restart, and checks that one run, decision, or plan resulted |
| A stream misses nothing | a test that subscribes from a cursor while events are being stored, with a subscriber too slow to keep up, and checks that every event arrived once, in order, or the stream ended with `ErrSubscriberBehind` |
| No incompatible API change ships unannounced | the API diff check |

**Worth revisiting:**

- if an operation is needed in `Engine` that a remote engine cannot honour;
- if the v0 rule's breaking changes start costing embedders more than a stable promise would cost us;
- if records through the sinks prove too little for another module to show a run.
