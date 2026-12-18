---
title: "ADR-014: The desktop binds internal/desktop over pkg/engine, opens *Local in OnStartup, and drops internal/app.Service"
lastUpdated: 2026-12-18
author: Brandon Manning
tags: [architecture, engine, desktop]
status: current
---

# ADR-014: The desktop binds internal/desktop over pkg/engine, opens *Local in OnStartup, and drops internal/app.Service

The issue that needs this decision: #126 (part of #125). It settles what [ADR-001](001-headless-engine-api.md) and [ADR-012](012-engine-on-local.md) left to the desktop's move onto `pkg/engine`, and amends [ADR-012](012-engine-on-local.md) to allow `task.title` edits in `Engine.Revise`. How the reads it leaves on the lent service become public is [ADR-015](015-view-documents.md).

## Context

`pkg/inkuna.Run` currently builds an engine through `internal/engine.New` before `wails.Run`, passes `internal/app.Service` directly to Wails's `Bind`, and gives the service the desktop window's dialogs (`app.WithDialogs`) and single event emitter (`app.WithEmitter`, [lifecycle.md](../lifecycle.md)). That exposes all 123 exported methods of `internal/app.Service` to the React view under `frontend/wailsjs/go/app/Service.*`:

- **17** map directly to `pkg/engine.Engine`'s 12 interface methods (`Plan`, `Revise`, `Approve`, `Start`, `Run`, `Runs`, `Decisions`, `Decide`, `Cancel`, `Resume`; `RunEvents` and `Changes` have no `Service` counterpart);
- **106** cover local run inspection, diffs, checks, comments, usage/cost, history deletion, worktrees, projects, git sync, trackers, configuration, secrets, runtimes, authentication, MCP servers, agents, rules, repository docs, dashboard aggregation, and 3 native dialogs;
- **9** have no production frontend caller (`ApprovePlan`, `StartApproval`, `WithdrawApproval`, `Doctor`, `ValidateWorkflow`, `Inbox`, `DocIndex`, `Skills`, and `LatestWorkflowRun`).

Moving the desktop onto `pkg/engine` in small pull requests without breaking Wails or the public API forces five decisions that every migration PR (#127–#141) depends on:

- **Import direction.** `pkg/engine` imports `internal/engine` and `internal/app`, so code that calls `pkg/engine` cannot live inside `internal/app.Service`.
- **Single-instance lock and startup errors.** Wails checks `SingleInstanceLock` inside `wails.Run` before `OnStartup`, so the data directory lock (`inkuna.lock`) must not be taken before `OnStartup` or a second launch fails with `ErrDataDirInUse` instead of bringing the existing window forward. Startup errors must also stay visible in the window rather than exiting before it opens. Meanwhile, [ADR-001](001-headless-engine-api.md#ownership-and-lifecycle) requires that `pkg/engine.Open` never return a half-started engine, and `pkg/inkuna/publicapi_test.go` forbids any `pkg/` package from naming an `internal/` type.
- **Events.** `Engine.Changes` covers `inkuna:inbox`, `inkuna:config`, and core `inkuna:runs` transitions, but does not carry `inkuna:checks`, `inkuna:check` (live check stdout/stderr), `inkuna:messages`, `inkuna:usage`, or non-transition `inkuna:runs` updates (step progress, worktrees, PRs, tracker changes, story completion).
- **Plan and rerun edits.** Desktop `ReviseWorkflow` and `PlanRerun`/`ReviseRerun` are currently stateless, **Approve & run** calls `StartWorkflow`, and `SetPlanTitle` edits `task.Title` and recomputes `workflow.Branching.Branch`. On `Engine`, `Revise` persists edits with a compare-and-swap digest and currently rejects any change to `task` ([ADR-012](012-engine-on-local.md#the-plan-document)).
- **Public API boundary.** Every type exported on `*pkg/engine.Local` must be public API (`pkg/inkuna/publicapi_test.go`), so purely desktop view-shaping helpers and native dialogs should not bloat `pkg/engine`.

Several things stay true:

- **`pkg/inkuna.Run` keeps its signature and behaviour**, and `examples/embed` keeps building from `pkg/` alone.
- **`pkg/engine` and `cmd/inkunactl` never import Wails** (`pkg/engine/nowails_test.go`).
- **The desktop regression suite (`task ci`) passes after every PR.**

## Options

**1. Target boundary for the 106 non-`Engine` bindings.**

- *Full decoupling with a clean `*Local` vs `internal/desktop` split* (chosen): real local engine capabilities live on `*pkg/engine.Local` with public `pkg/` types; native dialogs, screen aggregators, and pure view-shapers live in `internal/desktop`; `internal/app.Service` is unbound completely at the end (#141), and neither `pkg/inkuna` nor `internal/desktop` imports `internal/app` or `internal/storage`.
- *Core `Engine` methods only, leaving ~100 bindings on `internal/app.Service`*: fewer PRs, but leaves the desktop permanently bound to `internal/app.Service`.
- *Promote all ~114 UI-used methods onto `*pkg/engine.Local`*: lets external callers replicate every UI helper, but freezes desktop-only dialogs and view-shapers (`DocGraph`, `CommentTarget`, `Dashboard`) into public `pkg/engine` API.

**2. Lifecycle and sharing one engine during the transition (#127–#140).**

- *Open `*pkg/engine.Local` via `pkg/engine.Open` inside `OnStartup`, with a temporary `internal/engine` handoff deleted in #141* (chosen): honors ADR-001's "no half-started engine" rule and `publicapi_test.go`, keeps Wails's `SingleInstanceLock` ordering intact, and stores any `openErr` in `internal/desktop` for the view.
- *Add two-phase `New` + `Start` to `pkg/engine`*: avoids a transitional handoff, but weakens ADR-001 by exposing half-started engines to every public caller.
- *Keep `pkg/inkuna` calling `internal/engine.New` + `Start` permanently*: avoids touching `pkg/engine` lifecycle, but leaves `pkg/inkuna` permanently coupled to `internal/engine` and `internal/app`.

**3. Local-only and live events (`checks`, `check`, `messages`, `usage`, non-transition `runs`).**

- *Translate `Engine.Changes` to `inkuna:*` in `internal/desktop`, and add a typed `(*Local).LocalEvents` stream before #141* (chosen): keeps all 7 frontend event names in `frontend/src/events.ts` unchanged, leaves `Engine` unbroken, serves local CLI/TUI/embedder callers too, and lets `pkg/inkuna` drop `internal/app.WithEmitter` completely.
- *Keep `internal/app.WithEmitter` wired in `pkg/inkuna` permanently*: simpler short-term, but breaks strict separation by keeping `pkg/inkuna` coupled to `internal/app`.
- *Expand `Engine.Changes` `ChangeKind` for everything except live check output*: puts local-only details (such as worktree and check notices) into the persistent 7-day `Changes` table even when remote callers do not need them.

**4. `SetPlanTitle` and `Engine.Revise`.**

- *Allow `task.title` edits inside `Engine.Revise`* (chosen): recomputes `workflow.Branching.Branch` in the same CAS transaction, keeps one canonical plan-revision verb for desktop and headless callers, and updates the plan digest atomically.
- *Add `(*Local).SetPlanTitle(ctx, planID, digest, title)`*: keeps `Engine.Revise` staffing/access-only, but splits plan editing across two methods with different scopes (`Engine` vs `*Local`).

**5. Desktop `OperationID` generation.**

- *Generate in Go inside `internal/desktop` per IPC call* (chosen): keeps `frontend/src/bridge.ts` signatures unchanged because Wails IPC is local in-process; **Approve & run** uses two distinct IDs (`approve` and `start`).
- *Generate in `frontend/src/bridge.ts` and pass across IPC*: adds an `operationID` argument to every mutating Wails binding for retries that local IPC does not perform.

## Decision

**The desktop app binds `internal/desktop` over `pkg/engine` (`Engine` and `*Local`), opens `*Local` through `pkg/engine.Open` in `OnStartup`, translates `Changes` and `(*Local).LocalEvents` into the existing `inkuna:*` Wails events, and unbinds `internal/app.Service` once every slice has migrated.**

```mermaid
flowchart LR
    View["React view (bridge.ts, events.ts)"] -->|Wails IPC| Desktop["internal/desktop (dialogs, aggregators, opIDs, event bridge)"]
    Desktop -->|Wails EventsEmit| View
    Inkuna["pkg/inkuna.Run (wails.Run, SingleInstanceLock, window)"] -->|binds and opens in OnStartup| Desktop
    Inkuna -->|Open and Close| Local["pkg/engine (*Local implementing Engine)"]
    Desktop -->|Engine and *Local calls, Changes, LocalEvents| Local
    Local --> InternalEngine["internal/engine"]
    InternalEngine --> App["internal/app"]
    App --> Store["internal/storage"]
```

### 1. Boundary across the 123 current bindings

Every method currently bound on `internal/app.Service` moves to one of four places, across small vertical-slice PRs (#127–#141):

| Destination | Methods / areas | Rule |
| --- | --- | --- |
| `pkg/engine.Engine` (17 → 12) | `PlanWorkflow`, `ReviseWorkflow`, `StartWorkflow`, `PlanRerun`, `ReviseRerun`, `RerunWorkflowRun`, `WorkflowRun`, `WorkflowRuns`, `CancelWorkflowRun`, `ResumeWorkflowRun`, `AnswerInput`, `ApproveReview`, `RequestChanges` (plus `ApprovePlan`, `StartApproval`, `Inbox`, `LatestWorkflowRun` pruned) | Called through the 12 `Engine` methods with caller-chosen `OperationID`s. `Engine` gains no new methods. |
| `*pkg/engine.Local` | `Timeline` (ADR-010), `WithdrawApproval` (ADR-011), `SendBack` (sending back an ended run, which waits on no decision; #129), run-detail reads (`RunTask`, `RunContext`, `RunArtifacts`, `ReadArtifact`, `GateArtifacts`, `RunRounds`, `RunFailure`, `RunReview`, `RunResume`, `RunMessages`, `Threads`, `Thread`), diffs/commits/checks/comments/viewed (`RunChanges`, `RunFilePatch`, `RunCommits`, `RunChecks`, `CheckLog`, `RunComments`, `SaveComment`, `DeleteComment`, `ResolveThread`, `RunViewed`, `SetFileViewed`), usage/cost/history delete/worktree cleanup, projects/git sync/trackers/PRs/stories, config/secrets/TypeSafe, runtimes/provider auth/user MCP, agents/remote agents/catalog, rules/stage library/global definitions (`RulesToYAML`, `RulesFromYAML`, `RerunRuleEdits`), repo docs/doc reads (`Docs`, `DocContent`, `DocReads`), and `Capabilities` | Real local engine capabilities, including SQLite-backed state (`RunViewed`/`SetFileViewed`) and Go-validated transforms (`RulesToYAML`/`RulesFromYAML`/`RerunRuleEdits`). Every exported signature names `pkg/` types only (`publicapi_test.go`). |
| `internal/desktop` | Native dialogs (`ChooseDirectory`, `SaveCSV`, `SaveCheckLog`), screen aggregators (`Dashboard`, plan/run/rerun view enrichment), and pure view-shaping helpers (`DocGraph`, `CommentTarget`, `RunFileExcerpt`), plus `OperationID` generation and event translation | Owns Wails-bound desktop facade methods over `*pkg/engine.Local` and window callbacks (`window`). After #141, imports neither `internal/app` nor `internal/storage`. |
| Pruned / de-exported (9) | `Doctor` (becomes a package function for `cmd/inkunactl`), `ValidateWorkflow`, `Inbox`, `DocIndex`, `Skills`, `LatestWorkflowRun`, `ApprovePlan`, `StartApproval`, `WithdrawApproval` (moved to `*Local`) | Removed from generated Wails bindings as their slices migrate. |

### 2. Lifecycle and the transitional handoff

- **Pre-window setup.** Before `wails.Run`, `pkg/inkuna.Run` resolves the window `Title` from `opts.Product.Name` (defaulting to `"Inkuna"`) and computes `SingleInstanceLock.UniqueId` from the resolved data directory (`opts.DataDir`, `INKUNA_DATA_DIR`, `inkuna.yaml`, or default) without acquiring `inkuna.lock` or opening the store.
- **Open in `OnStartup`, close in `OnShutdown`.** `pkg/inkuna.Run` binds `internal/desktop` before `wails.Run` and opens `*pkg/engine.Local` via `pkg/engine.Open` inside `OnStartup`, after Wails has turned away any second launch. If `Open` fails, `internal/desktop` keeps `openErr` and returns it from bindings so the view displays the startup error as it does today. `*pkg/engine.Local` is never half-started. `OnShutdown` stops `internal/desktop`'s event subscribers and calls `local.Close(ctx)`.
- **Transitional slice-by-slice handoff (#127–#140).** While unmigrated bindings still live on `internal/app.Service`, `pkg/inkuna.Run` binds both `internal/desktop` and `internal/app.Service` and migrates `frontend/src/bridge.ts` one vertical slice per PR. To ensure both share the single open engine on the data directory without exporting any `internal/` type on `pkg/engine`, a temporary in-process handoff inside `internal/engine` connects the still-bound `Service` (and its local emitter) to the engine opened by `pkg/engine.Open`. Issue #141 deletes that handoff and removes `internal/app.Service` from `wails.Run`'s `Bind`.

### 3. Events

- **Wails event names stay unchanged.** `frontend/src/events.ts` keeps all 7 event names (`inkuna:runs`, `inkuna:inbox`, `inkuna:config`, `inkuna:checks`, `inkuna:check`, `inkuna:messages`, `inkuna:usage`).
- **`Changes` adapter (#128).** `internal/desktop` subscribes to `Engine.Changes` from now (empty cursor) on `OnStartup` and stops the subscription cleanly on `OnShutdown`. It translates:
  - `run.created`, `run.changed`, `run.deleted` → `inkuna:runs`;
  - `decision.waiting`, `decision.answered` → `inkuna:inbox`;
  - `config.saved` → `inkuna:config`.
  On `ErrSubscriberBehind`, it resubscribes from the error's cursor; on `ErrCursorExpired`, it emits reload notices (`inkuna:runs` with `""`, `inkuna:inbox` with `""`, `inkuna:config` with `""`) and resubscribes from now. Direct `service.emit` calls duplicated by `Changes` are removed.
- **Local-only and live events (`(*Local).LocalEvents`).** Before #141, `*pkg/engine.Local` adds a typed `LocalEvents(ctx)` stream carrying local-only/live notices that do not belong in the persistent 7-day `Changes` log: check lifecycle (`inkuna:checks`), live check output (`inkuna:check`), A2A thread updates (`inkuna:messages`), usage updates (`inkuna:usage`), and non-transition run notices (step progress, worktree removal, PR checks, tracker changes, story completion → `inkuna:runs`). `internal/desktop` translates those into the same Wails event names, and `pkg/inkuna` drops `internal/app.WithEmitter` completely.

### 4. Desktop engine semantics

- **`Engine.Revise` allows `task.title` edits (amends ADR-012).** On a planned (unstarted) task, `Revise` permits `task.title` to change in the plan document while continuing to refuse any other edit to `task` with `invalid`. Go cleans the title (`domain.CleanTitle`), recomputes `workflow.Branching.Branch` when branching is configured, and stores the updated task and workflow atomically under the same compare-and-swap check on `ReviseRequest.Digest`. `internal/desktop.SetPlanTitle` calls `Engine.Revise`.
- **Persistent plan edits and two-step approvals.** Approval screen edits persist via `Engine.Revise` (handling `ErrPlanChanged`). **Approve & run** stays one button in the view and makes two `Engine` calls: `Approve`, then `Start` ([ADR-011](011-approvals.md#the-desktop)).
- **What #130 settled for the approval screen.** `internal/desktop` keeps, for each plan it planned in this launch, the digest and document the engine last returned, and makes one `Revise` at a time from it, so `bridge.ts` carries no digest and quick successive edits never conflict with each other. **Approve & run** first stores an edit the screen sent that the engine has not (the branch is the stored one either way), then approves that digest, but only if Go's rebuilding of the edit is what the screen showed: a step whose staffing or access Go rebuilt differently, such as user MCP servers it would not grant, is refused for the person to review again (`app.CheckApprovalShown`, the check the service's own approvals made; fixed in #131). The screen's extras that `Plan` has no public type for yet (what planning decided and spent, its events, the agent candidates, the MCP servers) reach the desktop through a transitional context handoff in `internal/engine` (`WithPlanView`), as the prepared engine does, which goes when `*Local` serves them in public types.
- **Stored rerun plans.** Desktop reruns use `Engine.Plan` with `From`, `Engine.Revise` on the stored `rerun_plans` ID, and `Engine.Approve` + `Engine.Start` with `Resume` for both start-over and resume-in-place ([ADR-013](013-rerun-plans.md)).
- **Sending back a run.** `RequestChanges` on a run paused for review, with items, is `Engine.Decide` with `Review.Changes`. A run that ended (completed, failed, interrupted) waits on no decision, and a review sent back with only the run's draft comments has no `Review.Changes`, which `Decide` refuses; both go through `(*Local).SendBack` under its own `OperationID` (kind `send-back`), so `Engine` keeps its 12 methods (settled in #129).
- **What #131 settled for reruns.** The adapter holds each rerun plan by the run it reruns, as it holds a first plan, and **Rerun** stores an edit it has not, checks Go's rebuilding of it is what the screen showed, as **Approve & run** does, then approves and starts with `Resume`. What the rerun screen shows beside the plan (the run's project, the agent candidates, the MCP servers, and what resuming would do) and the rule edits for **Save these changes to the rule…** are read from the service, which `pkg/inkuna` lends the adapter (`desktop.Lend`) as part of the transitional handoff in [2](#2-lifecycle-and-the-transitional-handoff); the lend goes when `*Local` serves those reads (#148) and #141 unbinds the service.
- **What #132 settled for the run reads.** `(*Local).Timeline` serves a run's timeline content with public types ([ADR-010](010-engine-public-types.md)). The run detail's and the inbox's 14 reads (`WorkflowRun`, `WorkflowRuns`, `RunTask`, `RunContext`, `RunArtifacts`, `ReadArtifact`, `GateArtifacts`, `RunRounds`, `RunFailure`, `RunReview`, `RunResume`, `RunMessages`, `Threads`, `Thread`) move to `internal/desktop`, which asks `Engine.Run` whether a run exists and reads what the screens show through the lent service. Their views pull in about 40 types, so giving them public `*Local` types is its own issue, #148, before #141 removes the lend. `LatestWorkflowRun` is deleted.
- **What #133 settled for the Changes view (Phase 2 is hybrid: small, stable types become public `*Local` methods; large document types are lent until #148).** The Changes view's types are all small and stable, so its reads and writes are public on `*Local`: `RunChanges`, `FilePatch`, `FileExcerpt`, `RunCommits`, `RunViewed`, `SetFileViewed`, `RunChecks`, `CheckLog`, `RunComments`, `SaveComment`, `DeleteComment`, `ResolveThread`, with public types that write the same JSON keys the service's views did (`TestThePublicChangeTypesKeepTheViewsKeys`). Each runs under the caller's context bound to the service's lifetime (`service.bound`), so a cancelled request stops its git work and writes nothing. `RunFileExcerpt` is on `*Local` rather than `internal/desktop`, since it reads the run's git history; `CommentTarget` is the review bar's, so the desktop reads it through the lent service until #148. `SaveCheckLog` keeps `(*Local).StoredCheckLog` from #127, which exports the whole stored log.
- **What #134 settled for usage, cost, and history.** History deletion and disk cleanup are public on `*Local` (`PreviewDeleteTasks`, `PreviewDeleteRun`, `DeleteTasks`, `DeleteRun`, `RemoveRunWorktree`, which returns the run as `Run`, `StorageUsage`, `RemoveKeptWorktree`), with small types that write the view's JSON keys (`TestThePublicHistoryTypesKeepTheViewsKeys`). Usage and cost (`RunUsage`, `TaskCost`, `TaskCosts`) are larger and still change with pricing, so the desktop reads them through the lent service, and #148 lists them for public types.
- **What #135 settled for projects, branches, and trackers.** Projects, branch sync, settings sharing, and pull request checks are public on `*Local` (`InspectRepository`, `AddProject`, `PreviewRemoveProject`, `RemoveProject`, `ProjectBranches`, `FetchProject`, `UpdateBranch`, `DeleteBranch`, `ShareSettings`, `ProjectSync`, `CheckPullRequests`), with small git-shaped types that write the view's JSON keys (`TestThePublicProjectTypesKeepTheViewsKeys`), each under the caller's context bound to the service's lifetime. What a tracker shapes (`ImportLinearIssue`'s Linear issue, `RetryTrackerChange`'s tracker change, `MarkStoryDone`'s story and pull request) follows each tracker's capabilities and still changes, so the desktop reads those through the lent service, and #148 lists them.
- **What #136 settled for settings.** Secrets and the TypeSafe key are public on `*Local` (`SaveSecret`, `DeleteSecret`, `RemoveSecretDeclaration`, `SaveTypeSafeKey`), returning only an error, never a value; a request cancelled before it starts does nothing, and a write once started completes, so the keychain and `inkuna.yaml` never disagree halfway. `inkuna.yaml` itself (`Configuration`, `ValidateConfiguration`, `SaveConfiguration`) is the largest document the desktop edits, so it is lent until #148, and each secret change answers the form with the configuration read through the lent service.
- **What #137 settled for runtimes and providers.** Sign-ins (`Authentication`, `AuthenticateClaude`, `AuthenticateGitHub`, `AuthenticateLinear`, `ForgetLinearAuthentication`), the runtime probe (`TestRuntime`), and the person's own MCP servers (`UserServers`, `SignInUserServer`) are public on `*Local`, with small types that write the view's JSON keys and never a credential. A runtime's entry is part of `inkuna.yaml`, so `Runtimes`, `SaveRuntime`, and `DeleteRuntime` are lent with the rest of the configuration until #148.
- **What #138 settled for agents.** Agent definitions, remote agents' cards and pins, and catalog results are large documents, so `Agents`, `ParseAgent`, `SaveAgent`, `RemoteAgents`, `PreviewRemoteAgent`, `SaveRemoteAgent`, `CatalogItems`, `PreviewCatalogItem`, and `AddCatalogItem` are lent until #148. What needs none of them is public on `*Local`: `AgentLocations`, and `DeleteAgent`, `RepinRemoteAgent` (by the reviewed card's digest), `SetRemoteAgentEnabled`, and `DeleteRemoteAgent`, which return only an error; the desktop then lists the remote agents through the lent service.
- **What #139 settled for rules.** The rules and the stage library are documents (`rules.Document` and the global library's definitions), so `Rules`, `SaveRules`, `StageLibrary`, `CheckRules`, `ExpandRules`, `SaveGlobalDefinition`, `RulesToYAML`, and `RulesFromYAML` are lent until #148; `CheckRules` returns a small problem but takes the document, whose format a public method would fix. `GlobalDefinitionUsers` needs no document, so it is public on `*Local` (`DefinitionUser`).
- **What #140 settled for docs and the Dashboard.** A project's docs follow the frontmatter contract in [docs-index.md](../docs-index.md), so `Docs`, `DocContent`, and `DocReads` are public on `*Local` (`Docs`, `DocFolder`, `Doc`, `DocLink`, `DocContent`, `DocRead`). The docs graph (`DocGraph`) and the `Dashboard`, which gathers setup, health, and defaults from across the app, are lent until #148. With them, `internal/app.Service` has no method Wails binds: Wails writes it no bindings, `frontend/src/bridge.ts` reaches Go only through `internal/desktop`, and `TestThePageCannotCallTheLifecycleMethods` fails if an exported method reappears on it. #141 then removes it from `Bind`.
- **What #141 settled for the final boundary.** `pkg/inkuna.Run` binds `internal/desktop.App` and the embedder's `Options.Bind`, and never `internal/app.Service` (`bindings`, `TestRunBindsOnlyTheDesktopAdapterAndTheEmbeddersOwn`, which also fails when the generated models hold an `internal/app` type). `frontend/wailsjs/go/app/` no longer exists, and the view's tests mock only `desktop.App`. `internal/desktop` already imports neither `internal/app` nor `internal/storage` ([ADR-015](015-view-documents.md)). `pkg/inkuna` still imports `internal/app` to install the service's emitter and to read the product, capabilities, and single-instance ID before the engine opens: the `LocalEvents` stream that replaces the emitter was never given an issue before #141, so #162 takes it, and the last bullet of the final boundary below with it.
- **What #162 settled for local events.** `(*Local).LocalEvents(ctx)` returns a `LocalEventStream` of `LocalEvent{SchemaVersion, Kind, Run, Check, Thread}`, with six kinds: `run.updated`, `config.reloaded`, `checks.changed`, `check.output`, `thread.changed` (a `ThreadNotice` with the view's `taskId`, `contextId`, `agent`, and `state`), and `usage.recorded`. Their names differ from `Changes`' so a run's update is never read as its transition. `internal/engine` adds a fan-out hub to every engine's service (`app.AddEmitter`, so a test's own emitter still hears every event); a subscription keeps 1024 events for a busy reader, and one that cannot keep another is dropped and its reader sent `ErrSubscriberBehind`, so the service never waits on a reader. Nothing stores the events: a reader subscribes from now, and after falling behind reads again what it shows; the desktop then sends each event the stream covers with an empty payload, which a view that follows one run takes as every run. As for `Changes`, cancelling the context given `LocalEvents`, or `Close`, ends the stream, and a waiting `Next` returns that context's error. `internal/desktop` follows them beside `Changes` and sends each as the Wails event and payload the service sent before, so the view did not change. `pkg/inkuna` gives the service no emitter, reads the product, capabilities, and single-instance ID from `internal/engine.Engine` before the engine opens, and imports neither `internal/app` nor `internal/storage`.
- **`OperationID`s.** `internal/desktop` generates a fresh `OperationID` per IPC call in the form `desktop:<boot-id>:<seq>` (fitting [ADR-010](010-engine-public-types.md#ids)), using separate IDs for `Approve` and `Start`. `frontend/src/bridge.ts` signatures do not carry `OperationID`s.

### 5. Strict final boundary

Once #141 lands:

- `pkg/inkuna.Run` binds only `internal/desktop` (plus caller-supplied `opts.Bind`) and manages the engine exclusively through `pkg/engine.Open` and `(*Local).Close`.
- Neither `pkg/inkuna` nor `internal/desktop` imports `internal/app` or `internal/storage` (`internal/desktop` since #148, `pkg/inkuna` since #162).
- `frontend/wailsjs/go/app/Service.*` no longer exists.

### Left open

| Question | Settled by |
| --- | --- |
| Whether `internal/desktop` coalesces a burst of `Changes` or `LocalEvents` notices for one run | Settled by #128: it does not. Each notice is sent as it comes, since a burst is a handful per run and each listener only refetches ([lifecycle.md](../lifecycle.md#events)); a later UI performance change may revisit it if profiling warrants |
| Whether any `*Local` capability (such as projects, config, or run diffs) is later promoted to `Engine` or an optional interface for remote clients | ADR-002 and the hosted-engine work |
| Exact `(*Local).LocalEvents` struct and buffer sizing | Settled by #162 (after #141, not before it): see what #162 settled above |

## Consequences

**Easier:**

- The desktop app exercises the exact same planning, revision, approval, rerun, decision, and event paths as headless callers and tests — no dual desktop-vs-engine code paths.
- `pkg/engine` stays clean of native dialogs and UI-only screen aggregators, while `*Local` offers every real local engine capability to CLIs, TUIs, tests, and embedders.
- Every migration PR is a small vertical slice where `task ci` verifies Go, Wails bindings, and React tests together.

**Harder:**

- Each Phase 2 slice must define public `pkg/engine` types and conversions for its `*Local` methods so no `internal/` type leaks across `pkg/`.
- During #127–#140, `frontend/src/bridge.ts` and Vitest mocks span two Wails binding namespaces (`internal/desktop` and the shrinking `internal/app.Service`) until #141 removes `Service`.
- Allowing `task.title` in `Engine.Revise` requires atomic persistence of both `task` and `workflow` under the CAS digest check.

**What later work must keep true, and where Go enforces it:**

| Rule | Where Go enforces it |
| --- | --- |
| Every package under `pkg/` (`pkg/engine`, `pkg/event`, `pkg/extension`, `pkg/inkuna`) names no `internal/` type | `pkg/inkuna/publicapi_test.go` (explicitly asserting all four packages in #127) |
| `pkg/engine` and `cmd/inkunactl` never import Wails | `pkg/engine/nowails_test.go` |
| The page cannot call lifecycle methods on `internal/desktop` (or `Service` while bound) | `TestThePageCannotCallTheLifecycleMethods` in `pkg/inkuna/inkuna_test.go` |
| `Engine.Revise` updates `task.title` and `workflow.Branching.Branch` atomically under CAS, and still refuses all other `task` edits | contract tests in `pkg/engine` and `internal/app` (#130) |
| `Changes` translation preserves `inkuna:*` event names, recovers from `ErrSubscriberBehind`/`ErrCursorExpired`, and leaks no goroutines on `Close` | unit and lifecycle tests in `internal/desktop` (#128) |
| `pkg/inkuna` does not bind `internal/app.Service` | `TestRunBindsOnlyTheDesktopAdapterAndTheEmbeddersOwn` in `pkg/inkuna` (#141) |
| `internal/desktop` imports neither `internal/app` nor `internal/storage` | `TestTheDesktopImportsNeitherTheServiceNorTheStore` in `internal/desktop` (#148) |
| `pkg/inkuna` imports neither `internal/app` nor `internal/storage` | `TestTheDesktopAppImportsNeitherTheServiceNorTheStore` in `pkg/inkuna` (#162) |
| Every `inkuna:*` event keeps its name and payload whether `Changes` or `LocalEvents` carries it | `TestEveryLocalEventBecomesTheViewsEvent` in `internal/desktop` and `TestTheServicesNoticesAreReadAsLocalEvents` in `pkg/engine` (#162) |
| External embedders continue building against `pkg/` alone | `task build:example` (`examples/embed`) in `task ci` |

**Worth revisiting:**

- if `*Local` accumulates public types that no non-desktop caller uses and a separate local-management subpackage under `pkg/` would keep `pkg/engine`'s docs cleaner;
- if remote clients need read/write access to projects, configuration, or diffs, which would justify optional interfaces beside `Engine`.
