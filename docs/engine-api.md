---
title: The engine API
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [architecture, engine, api]
status: draft
---

# The engine API

`pkg/engine` lets a program drive Inkuna's engine without the desktop window: plan a task, let a person look at the plan and edit it, start it, follow it, answer what it waits on, and cancel or resume it. This document walks the three callers it is built for through those steps. [ADR-001](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/001-headless-engine-api.md) decides who owns an engine and what it guarantees. [ADR-010](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/010-engine-public-types.md) decides the types used here. The run events it streams are [ADR-009](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/009-store-behind-an-interface.md)'s envelope (`pkg/event`).

`pkg/engine` defines the `Engine` interface and every type below, and an engine opens and closes (`engine.Open`, `(*Local).Close`). `Options.ShutdownPolicy` chooses whether `Close(ctx)` cancels active runs at once (`ShutdownCancel`, the default, which ends processes that have not stopped when `ctx` expires) or stops accepting new work and waits for active runs to finish until `ctx` expires before cancelling what remains (`ShutdownDrain`), flushing state and releasing the data-directory lock before returning. `*Local` implements `Engine`: the reads (`Run`, `Runs`, `Decisions`, `RunEvents`, and `Changes`) and every operation (`Plan`, `Revise`, `Approve`, `Start`, `Decide`, `Cancel`, and `Resume`), each operation under an operation ID stored as [ADR-012](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/012-engine-on-local.md) decides. `Decide` names the decision as the person saw it, in its run, stage, and round, and approving one review gate approves the run's pause. A live run's `Cancel` signals it and is stored once accepted; its state follows when the run ends. A rerun of a stopped run is planned with `From`, which stores the plan the run ran as a plan of its own, then revised and approved as any plan; its approval is started with `Resume`, starting over as a new run or resuming the run in place ([ADR-013](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/013-rerun-plans.md)).

## The methods

| Step | Method | Changes state |
| --- | --- | --- |
| Plan a task, or a rerun of a stopped run | `Plan` | yes: it calls the orchestrator |
| Plan a task without saving the task or the plan | `(*Local).DryRun` | yes: it calls the orchestrator, and every time it is asked, since it keeps no operation |
| Edit the plan | `Revise` | yes |
| Approve the plan a person saw, then start a run from the approval | `Approve`, `Start` | yes |
| Read a run, or list runs | `Run`, `Runs` | no |
| Follow a run's events | `RunEvents` | no |
| Learn that something changed anywhere | `Changes` | no |
| List what runs wait on, and answer it | `Decisions`, `Decide` | `Decide` does |
| Stop a run, or start a stopped one again | `Cancel`, `Resume` | yes |

Every method that changes state takes an `OperationID` that the caller picks. Sending the same request again with the same ID returns what the first one did and does nothing twice. That is how a caller recovers from an answer it never received.

## The CLI

A command such as `inkunactl workflow run` opens an engine on the data directory, drives one task to its end or to a review gate, and closes it ([cli.md](cli.md#commands)).

```mermaid
sequenceDiagram
    participant CLI as inkunactl
    participant E as engine.Local
    participant P as person
    CLI->>E: Plan(OperationID, project, task)
    E-->>CLI: Plan (ID, Digest, Stages, Document)
    CLI->>P: show the stages
    P-->>CLI: edits the document (optional)
    CLI->>E: Revise(OperationID, ID, Digest, Document)
    E-->>CLI: Plan (same ID, new Digest)
    P-->>CLI: approves
    CLI->>E: Approve(OperationID, ID, Digest)
    E-->>CLI: Approval
    CLI->>E: Start(OperationID, Approval)
    E-->>CLI: Run
    CLI->>E: RunEvents(run, after "")
    loop until io.EOF
        E-->>CLI: event.Event
        Note over CLI: on run.waiting, Decisions(run), ask the person, Decide(OperationID, ...)
    end
```

1. **Plan.** Each evaluation stage in the summary lists its `commands`; one without any checks nothing, and a run names it in `nothingChecked`. `Plan` takes the project and the task: title, objective, acceptance criteria, constraints, and kind. It returns the plan's stage summary for the CLI to print, and the document for an editor.
2. **Edit.** The CLI writes the document to a file, opens the person's editor, and sends the result to `Revise` with the digest it started from. A document Go cannot validate is refused with the reason, which the CLI prints so the person can fix it. If the plan changed since the CLI read it, the result is `ErrPlanChanged`.
3. **Approve and start.** `Approve` names the plan and the digest the person saw, and records their approval ([ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md)). `Start` names the approval. A plan that changed after they saw it, or whose rules changed, is not started.
4. **Follow.** `RunEvents` streams the run's events until it ends. It reads them from the store, a page at a time as the CLI asks, and looks for new ones while the run is live, so a slow reader holds up nothing and never falls behind. With `--jsonl`, the CLI prints each event as it is; with `--json`, it writes one versioned result envelope to stdout ([cli.md](cli.md), [ADR-017](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/017-cli-output-exit-codes-noninteractive.md)). Otherwise it prints a line per event from its kind and facts. It never needs the content, which `(*Local).Timeline` serves when the person asks for it.
5. **Answer.** On `run.waiting`, the CLI reads `Decisions` for the run, shows the question and its options, and sends the answer with `Decide`. A policy that refuses is shown with its reason.
6. **Retry.** The CLI makes each operation ID from a key for its invocation and the step, such as `cli-<random>:start` or `cli-<random>:decide:<decision>`. Run again with `--operation-id KEY`, it sends the same requests and gets the same plan and run back.
   - A repeat returns the object the first request made, as it is now: a retried `Start` shows the run's current state. A refused request is answered with the same refusal for 7 days. A request that failed, such as one whose context was cancelled before its object was made, is not stored, and sending it again tries again.
   - Cancelling the context a request was sent with stops it only until its object is being written: `Plan`'s calls to the orchestrator end, and the plan is saved whole or not at all. A `Plan` that failed may leave behind what its calls spent, and the task they planned, but no plan.

### Reading without an engine

`inkunactl workflow status`, `events`, and `decisions` only read, so they do not open an engine, which would take the data directory's lock ([ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md)). They open an `engine.Reader` with `engine.OpenReader`. It opens the database read-only (SQLite's `mode=ro`), takes no lock, and migrates nothing, so it works beside the desktop app or an engine in another process. It refuses a database whose migrations are not exactly this build's.

A `Reader` has `Engine`'s reads, `Run`, `Runs`, `Decisions`, and `RunEvents`, and returns what `*Local` returns for the same directory, because both map the store through the same code. Its `RunEvents` follows a live run by looking for the events its owner stores. Like the engine's, it refuses a cursor past the run's last event as invalid, since no stream of that run gave it. A run whose engine crashed stays live in the database until the next engine on the directory marks it interrupted, so a caller following one bounds the wait with its context. `Close` ends the reader's streams with `ErrClosed` and closes the database.

A `Reader` and a `*Local` also have `Manifest` and `Patch`, which are not part of `Engine` ([ADR-022](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/022-run-manifest.md)). `Manifest` returns the document `inkunactl run manifest` prints ([cli.md](cli.md#the-run-manifest)). `Patch` makes the run's patch again from the project's repository and writes it only when its hash is the one the run recorded. Otherwise it writes nothing and returns `ErrPatchUnavailable`, wrapped with why.

## The desktop

The desktop is the same workflow with more screens, and it learns of changes it did not make.

- **One stream for every view.** The desktop subscribes to `Changes` once, from now: an empty cursor sends only what changes from the call on, and the stream's cursor says where it is, to reconnect from. Notices are kept 7 days, written in the transaction of the change they report, except `config.saved`, written once `inkuna.yaml` is replaced. Deleting a run's history removes its notices but the `run.deleted` one, which names it until it expires. Each notice says what changed and names it, and the view open on that object reads it again through `Run`, `Runs`, or `Decisions`. This replaces the seven Wails events the view listens for today ([lifecycle.md](lifecycle.md#events)).
- **The plan editor edits the document.** The approval screen shows the summary, edits the document, and sends each change to `Revise`. The desktop adapter keeps the digest each plan it shows is at, and makes one edit at a time from it, so edits sent in quick succession each start from the one before; one made elsewhere meanwhile is `ErrPlanChanged`, and the screen asks for the task to be planned again. A title change is a `Revise` too. The reason Go gives for refusing an edit is shown beside the field, as it is today.
- **The inbox is `Decisions`.** Each kind of item is answered with its own control: a text box, Allow or Deny, Sign in or Skip, a check's options, or Approve and Request changes with the items to send.
- **Local things stay local.** Run diffs, worktrees, the timeline's content, history deletion, and settings use `*Local`'s own methods, never `Engine`. A screen too large for public types is a versioned view document `*Local` serves ([ADR-015](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/015-view-documents.md)).
- **Live notices are local events.** What changes between a run's transitions, a check's output, an agent conversation, usage being recorded, and the configuration being taken up are `(*Local).LocalEvents`: a stream from when it subscribed, which nothing stores. A reader that falls behind gets `ErrSubscriberBehind`, subscribes again, and reads again what it shows.
- **Only the desktop adapter is bound.** `pkg/inkuna.Run` gives Wails `internal/desktop.App`, which calls `Engine` and `*Local`, and the embedder's `Options.Bind`; never the service behind the engine (#141).
- **Sending back an ended run is local too.** `Decide` with `Review.Changes` answers a review a client was asked. The desktop also sends back a run that completed, failed, or was interrupted, which waits on no decision, with `(*Local).SendBack` under an operation ID ([feedback-loop.md](feedback-loop.md#reopening-an-ended-run)).

## A client of a remote engine

A program on another machine drives an engine it does not own. The calls are the same. What differs is the connection.

- **It never closes the engine.** A client closes only its own connection. The engine's host decides when the engine stops ([ADR-001](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/001-headless-engine-api.md#ownership-and-lifecycle)).
- **It reconnects from cursors.** After a dropped connection, it calls `RunEvents` again from the last cursor it was given, and gets every event after it once. `ErrSubscriberBehind` means it read too slowly: it resubscribes from the cursor the error carries. `ErrCursorExpired` means it was away too long: it reads the run or the decisions again, and subscribes from now.
- **It retries by operation ID.** A request whose answer was lost is sent again unchanged. A different request under the same ID gets `ErrOperationConflict`, so a client that changes a request makes a new ID for it.
- **It sees no local paths.** A `Run` carries no worktree or file path. The content of a run stays on the machine that ran it.

Who may connect to a hosted engine, and which runs each caller may read, is ADR-016's decision, which [ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md) set aside. Until then, no engine is served outside its own process, and a run started from `inkunactl` is owned by the process that started it.

## Errors a caller handles

| Error | What the caller does |
| --- | --- |
| `*Refusal` | Show `Reason`. Its `Code` says whether the request was malformed (`invalid`), came at the wrong time (`state`), was refused by a policy (`policy`), is for a plan that changed under its approval (`approval`), or is over a budget (`budget`). |
| `ErrPlanChanged` | Read the plan again, show it, and ask again. |
| `ErrNotFound` | The run, plan, or decision does not exist, or its history was deleted. |
| `ErrOperationConflict` | A bug in the caller: the same operation ID was used for two different requests. |
| `ErrSubscriberBehind`, `ErrCursorExpired` | Resubscribe, as above. |
| `ErrClosed`, `ErrDataDirInUse` | The engine is gone, or another one owns the data directory. |
