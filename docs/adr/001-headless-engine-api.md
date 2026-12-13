---
title: "ADR-001: A headless engine in pkg/engine, behind a small Engine interface"
lastUpdated: 2026-12-13
author: Brandon Manning
tags: [architecture, engine, extensions]
status: current
---

# ADR-001: A headless engine in pkg/engine, behind a small Engine interface

The issue that needs this decision: #68.

## Context

Nothing can plan or run a workflow without the desktop window. `pkg/inkuna.Run` builds `internal/app.Service` and hands it to `wails.Run` in the same call, and the service depends on the window in ways [lifecycle.md](../lifecycle.md) maps:

- it sends change events only when Wails started it;
- three of its bindings open native dialogs;
- `internal/app` imports the Wails runtime;
- it keeps startup errors for the view to show rather than returning them.

`inkunactl` and the offline fixture already drive a `Service` without a window, but they get no events, and they reach it through `internal/`, which another module cannot import.

The engine is about to be extracted, and its public requests, results, and errors defined. Those changes need four things settled first: where the engine lives, what it promises, and how it relates to the extension points that already exist ([extensions.md](../extensions.md)). The answers constrain every later caller: the desktop app, `inkunactl`, a module that embeds Inkuna, and a process that hosts the engine for others.

Several things are already true and stay true:

- **`pkg/` names no `internal/` type.** `pkg/inkuna/publicapi_test.go` enforces it.
- **Go is the only validator.** An extension can only refuse ([architecture.md](../architecture.md#trust-boundaries)).
- **Storage stays local.** SQLite holds run state on the machine that runs the work, and records leave only through the sinks ([extensions.md](../extensions.md#storage)).
- **No shell, no push, no permission bypass.** Workers start with no shell, nothing is pushed without approval, and no provider permission is bypassed (`SECURITY.md`).

## Options

**1. A concrete type only: `engine.Open` returns `*engine.Engine`.**

- Adding a method never breaks anyone.
- No other implementation can exist. A caller that wants a fake defines its own interface.
- An engine in another process would need its own client type, which callers would have to switch to. Making both share a type later is a breaking change.

**2. An interface only: `engine.Open` returns `Engine`, and the implementation is unexported.**

- Other implementations are possible: a fake, a wrapper, or a client for an engine in another process.
- Methods that only make sense in this process have nowhere to go. That covers the data directory, editing `inkuna.yaml`, and removing a worktree. They would need a second interface or another package.
- Adding any method breaks every outside implementation.

**3. Both: an `Engine` interface of the verbs every engine shares, and a concrete `*engine.Local` that implements it and carries the rest.**

- Callers that only drive runs depend on `Engine`, so a local engine and a remote one are interchangeable for them.
- Local-only methods grow on `*Local` without breaking anyone.
- The cost is a rule that has to be kept: which verbs belong in `Engine`.

**4. Grow `pkg/inkuna` instead of adding a package.**

- One package fewer.
- The headless API would sit in the package that imports Wails, so it could not be checked for having no GUI dependency.

## Decision

**Option 3.** The engine lives in `pkg/engine`. It exports an `Engine` interface and a concrete `*Local` that implements it.

### The interface

`Engine` holds only verbs that mean the same thing for an engine in this process and one in another. The shape:

```go
package engine

type Engine interface {
	Plan(ctx context.Context, request PlanRequest) (Plan, error)
	Start(ctx context.Context, request StartRequest) (Run, error)
	Run(ctx context.Context, id RunID) (Run, error)
	Runs(ctx context.Context, query RunQuery) ([]Run, error)
	Events(ctx context.Context, id RunID, after Cursor) (EventStream, error)
	Decide(ctx context.Context, request DecisionRequest) error
	Cancel(ctx context.Context, id RunID) error
	Resume(ctx context.Context, request ResumeRequest) (Run, error)
	Close(ctx context.Context) error
}

// Open starts the engine on a data directory in this process.
func Open(ctx context.Context, options Options) (*Local, error)

var _ Engine = (*Local)(nil)
```

The request, result, and error types are defined in the issue that follows this record. Every verb in `Engine` must meet four conditions:

- it takes a `context.Context`;
- it takes and returns only `pkg/engine` values that can be serialized;
- it identifies a run by a `RunID` that stays the same across restarts (today's execution ID);
- it returns nothing the caller must open on this machine, such as a file handle or a worktree path.

A verb that fails any of these goes on `*Local`.

`Options` carries what `pkg/inkuna.Options` carries today without the view: `DataDir`, `Product`, and `Extensions`. It gains a field only when an embedding caller needs one.

### Lifecycle and ownership

- **`Open` does what `app.New` and `Service.Startup` do today, and returns the error.** That covers registering extensions, loading the configuration, taking the data directory's lock, ending workers a crash left running, opening and migrating the store, marking interrupted runs, starting the sinks, and starting the bus. There is no half-started engine to keep an error in.
- **`Close` does what `Shutdown` does, in the same order** ([lifecycle.md](../lifecycle.md#shutdown)). It returns only once every child process the engine started has ended. It is safe to call twice, and after it every verb returns `ErrClosed`.
- **The engine owns its lifetime context.** `Open`'s context bounds opening only. The engine's own context is cancelled at `Close`. No context doubles as a "has a window" flag.
- **One engine owns a data directory.** The data directory lock is the guarantee. A second `Open` on the same directory, in this process or another, returns `ErrDataDirInUse`. Before `pkg/engine` is first tagged, every process that writes `inkuna.db` takes that lock or goes through an engine. That includes `inkunactl`'s `tasks`, `usage`, `cost`, and `diff`, which open the store without the lock today. Whether the engine lives in a foreground process or a long-running one is ADR-002's decision.

### Events

- **Read through a cursor.** A caller reads a run's events through `Events`: first what is stored after the cursor, then each new event as it is stored. The cursor is the event's number in the run's timeline. A caller that disconnects resumes from the last cursor it saw and misses nothing.
- **ADR-007 owns the payload.** The event payload is the versioned envelope that ADR-007 defines. Until then, the engine does not publish a payload it would have to change.
- **No emitter.** The engine has no single emitter and nothing tied to Wails. The desktop's seven change notifications, `inkuna:runs` and the rest ([lifecycle.md](../lifecycle.md#events)), become one subscriber among others, fed by the same source. They are the view's contract, not the engine's.

### What stays out of the engine

- **Native dialogs.** `ChooseDirectory`, `SaveCSV`, and `SaveCheckLog` move to the desktop adapter, which passes the engine a path.
- **Single-instance handling.** The single-instance lock and bringing a window forward stay in `pkg/inkuna`.
- **Frontend assets, the Dock icon, and `Bind`.** These stay in `pkg/inkuna`.
- **No Wails import.** Nothing under `pkg/engine` imports Wails, directly or through `internal/`. A test enforces this.

### The desktop app

`pkg/inkuna.Run` keeps its signature and behaviour. It becomes the desktop adapter: it opens a `*Local` and binds the service behind it until the desktop moves onto `Engine` itself. That move is later work, and it changes nothing a person sees.

### Compatibility

- **The v0 rule applies to `pkg/engine` as it does to `pkg/extension`.** While the module is `v0`, a breaking change is allowed, and the release notes call it out ([extensions.md](../extensions.md#stability)).
- **What counts as breaking:**
  - Adding a method to `Engine` is a breaking change, because it breaks every outside implementation. So is changing or removing anything exported.
  - Adding a method to `*Local`, a field to a request or result, or a new optional interface is not breaking. An optional interface is one an implementation may satisfy and a caller checks for with a type assertion, as `http.Flusher` works.
- **Results and events carry a `SchemaVersion`.** A request may carry one too, and an engine refuses a version it does not know rather than misreading it.
- **CI compares the API with the last release.** A check compares the exported API of `pkg/...` with the last release tag and fails on an incompatible change that is not acknowledged. The issue that adds it settles how a deliberate break is acknowledged. The check covers `pkg/extension` and `pkg/inkuna` as well as `pkg/engine`, and it is in place before `pkg/engine` is first tagged.

### Storage

**Records only.** Another module can store the records it receives through the sinks, and may need more kinds of record than audit events and usage to show a run and its stages. Run state stays in SQLite on the machine that runs the work. The store is not an extension point for now, and nothing in `Engine` exposes a storage handle or a storage type, so the store can change behind `Engine` without breaking a caller. Making it pluggable is left to its own record ([Left open](#left-open)).

### Runtimes

**Another module may provide a model runtime**, through a new, narrow interface in `pkg/extension` that a `Registrar` method registers.

- **Not `runtime.AgentRuntime`.** That interface stays internal, because it carries the whole event model.
- **Public types only.** The new interface takes and returns only public types: what to send the model, and the handoff and usage that come back.
- **Go keeps control.** Permissions, allowed paths, approvals, routing, limits, cancellation, and usage accounting work as they do for every other runtime.
- **Read-only stages first, such as planning and review.** A runtime that edits files or runs commands may do so only through tools Inkuna provides and checks under the same rules as any worker.

The interface's exact shape is settled in its own issue. Until it is built, [extensions.md](../extensions.md#later-points) still lists runtimes as having no extension point.

### Authorization and secrets

**The engine uses the existing points.**

- `IdentityProvider` says who is acting.
- `Policy` can refuse at the same decision points the app uses today: `plan.approve`, `review.approve`, `permission.grant`, and the rest.
- `SecretStore` stands in for the keychain.

There is no separate `Authorizer` or `SecretProvider`. A wrapper around `Engine` is never an authorization layer: every decision is still made, and recorded, inside the engine. A headless host that has no keychain supplies secrets through the environment or a registered `SecretStore`.

### Left open

| Question | Settled by |
| --- | --- |
| The request, result, and error types, the `Cursor` and `EventStream` shapes, and what `Decide` covers | the issue that defines the engine's public types |
| A foreground process or a long-running service, and who owns the engine's lifetime | ADR-002 |
| The run state machine and what recovery promises | ADR-006 |
| The event envelope | ADR-007 |
| The runtime interface | its own issue |
| Whether the store becomes an extension point, and what that would make public | its own record, when a caller needs run state somewhere other than local SQLite |
| Configuration and definition edits, and the read-only queries the view uses, on `*Local` or in `Engine` | the issue that moves the desktop onto the engine |

## Consequences

- **Easier:**
  - A caller that drives runs, such as a CLI, a test, or a process that serves other machines, works against `Engine` and does not care where the engine runs.
  - A headless binary needs no GUI libraries.
  - Events reach every caller, not only the window.
- **Harder:**
  - `Engine` grows only on purpose. A verb that seems to belong there costs a breaking release, so most features land on `*Local` first.
  - Every value that crosses `Engine` is a public, versioned type, converted from `internal/` at the boundary, as `pkg/extension`'s are.
- **What later work must keep true, and where Go will enforce it:**
  - `pkg/` names no `internal/` type: `pkg/inkuna/publicapi_test.go`, extended to `pkg/engine`.
  - `pkg/engine` does not import Wails: a dependency-graph test added when the engine is extracted.
  - `*Local` implements `Engine`: the compile-time assertion above.
  - One engine per data directory: the data directory lock, and a test that a second `Open` gets `ErrDataDirInUse`.
  - `Close` leaves no child process running: a shutdown test with fake runtimes. The commands that bypass `internal/proc` today ([lifecycle.md](../lifecycle.md#child-processes)) are moved onto it first.
  - An incompatible API change does not ship unannounced: the API diff check.
- **Worth revisiting:**
  - if a verb is needed in `Engine` that a remote engine cannot honour;
  - if the v0 rule's breaking changes start costing embedders more than a stable promise would cost us;
  - if records through the sinks prove too little for another module to show a run.
