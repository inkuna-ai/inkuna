---
title: App lifecycle
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [architecture, engine, lifecycle]
status: current
---

# App lifecycle

This document follows Inkuna from launch to quit: what starts, in what order, what it owns while it runs, and what it ends on the way out. It also marks each place where that lifecycle depends on the desktop window. The desktop runs on `pkg/engine` through `internal/desktop.App` ([ADR-014](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/014-desktop-engine-migration.md)), and since #141 Wails binds no method of `internal/app.Service`: `internal/engine` builds the engine with no window, `pkg/engine` opens it for headless and desktop callers, and `pkg/inkuna` binds `internal/desktop.App`, with the window's dialogs, and the embedder's own `Options.Bind`. `internal/app` imports no Wails and owns no native dialogs. The view's live events come from `*Local`'s `LocalEvents` since #162. The rest of the headless engine described in [ADR-001](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/001-headless-engine-api.md) is pulled out of `Service` in steps, so this map is where to look first when a change moves something across that line.

## Who builds a service

`internal/engine` is the one composition root. `engine.New` builds the service (`app.New`) and touches nothing on disk, `Start` starts it (`app.Startup`), `Open` does both and returns no engine when either fails, and `Close` shuts it down (`app.Shutdown`). Calling `Close` twice is safe, and `Start` after `Close` returns `ErrClosed`. The lifecycle is package functions, not methods, because Wails binds every exported method of the service, and from the page `Shutdown` would end every run with the window still open.

Four callers build a `Service`. Only one of them has a window, and only that one links Wails.

| Caller | How | Data directory | Events | Wails |
| --- | --- | --- | --- | --- |
| The desktop app | `pkg/inkuna.Run`: builds the engine (`internal/engine.New` with `WithEmitter` from the window) and `internal/desktop.App` (with the window's dialogs), runs `wails.Run`, opens `*pkg/engine.Local` via `pkg/engine.Open` in `OnStartup`, and closes it in `OnShutdown` | discovered (`INKUNA_DATA_DIR`, `inkuna.yaml`, the default) or `Options.DataDir` | sent to the view | yes |
| A caller of `pkg/engine` | `engine.Open`, then `Close` | discovered, or `Options.DataDir` | dropped | no |
| `inkunactl doctor` | `internal/engine.New` on a directory under the system temp directory, then `Start` and `Close` (`cmd/inkunactl/main.go`). A failed start is reported by the checks, not returned. | a throwaway one | dropped | no |
| The offline fixture | `app.New` with `WithClock`, `WithRuntimes`, `WithConfiguration`, `WithSecrets`, `WithEnvironment`, then `app.Startup` (`internal/testutil/fixture`) | per test | dropped | no |

The `inkunactl` history commands (`tasks`, `usage`, `cost`, `diff`) build no service. They open `inkuna.db` directly (`cmd/inkunactl/database.go`): the commands that only read open it read-only, and `tasks delete` takes the data directory lock first. See [Storage ownership](#storage-ownership).

## Startup

```mermaid
sequenceDiagram
    participant Root as pkg/inkuna.Run
    participant New as engine.New (app.New)
    participant Wails as wails.Run
    participant Svc as engine.Start (app.Startup)
    participant Init as initialize
    Root->>New: dataDir, product, extensions, the window's emitter
    New->>New: registerExtensions (refuses a broken build first)
    New->>New: config.Load, configureExtensions
    New->>New: applyConfig (runtimes, secret store, notifier, task slots)
    Root->>Wails: options.App (assets, SingleInstanceLock, Bind desktop.App and Options.Bind)
    Wails->>Root: OnStartup(ctx), once a second launch was turned away
    Root->>Root: give ctx to the window's dialogs and emitter
    Root->>Svc: pkg/engine.Open (adopts prepared engine and starts it)
    Root->>Root: desktop.Attach starts the Changes bridge
    Svc->>Init: initialize()
    Init->>Init: lockDataDir (inkuna.lock)
    Init->>Init: proc.EndLeftOver (workers a crash left running)
    Init->>Init: storage.Open (migrates), artifact.New
    Init->>Init: startSinks (outbox delivery loops)
    Init->>Init: MarkInterruptedExecutions
    Init->>Init: ensureBus (A2A bus, human agent)
    Svc->>Svc: adoptProjects, refreshSources
```

- **`app.New` touches no state.** It registers the extensions, loads and checks the configuration (`config.LoadDataDir(dataDir)`, which reads `<dataDir>/inkuna.yaml` when present and `INKUNA_CONFIG` is unset, and falls back to `config.Load` otherwise), and builds what the configuration derives (`applyConfig`): one adapter per declared runtime, the secret store (the keychain unless an extension or `WithSecrets` gives one), the notifier, and the task-slot semaphore. It opens nothing on disk except `inkuna.yaml`.
- **The desktop starts the engine in `OnStartup`.** Wails needs the service to bind before `wails.Run`, and its single-instance check runs inside `wails.Run`. Starting earlier would take the data directory first, so a second launch would fail with `ErrDataDirInUse` instead of bringing the first window forward. `engine.Open`, for a caller with no window, builds and starts in one call.
- **`Startup` owns the data directory.** `initialize` takes the lock before anything else, because opening the store marks every live run interrupted (`MarkInterruptedExecutions`), stores the usage of each model call a crash stopped, rebuilt from its events ([architecture.md](architecture.md#usage-accounting)), and ends workers a crashed Inkuna left running (`proc.EndLeftOver`). Doing either beside another live Inkuna would break that Inkuna's runs. The sinks start just before, so the end an interrupted run is given, and each call rebuilt, is queued for them. Calling `Startup` more than once returns the first call's result, and calling it after shutdown returns `ErrClosed`.
- **A failed startup is returned, and kept, not retried.** `Startup` returns the error and stores it in `initErr`. `engine.Open` returns it, and no engine. The desktop does not: every binding returns it through `ready()`, so the view can show it, and nothing clears it: the app has to be started again. `ready()` calls `initialize` itself only when `Startup` never ran.
- **`adoptProjects` and `refreshSources` run after `initialize`.** Adopting may save `inkuna.yaml`, which takes `configMu`. `refreshSources` starts the one background refresh of definition-source snapshots, which `sourcesCancel` stops.

## Shutdown

```mermaid
flowchart TD
    Quit["engine.Close, which the desktop calls from OnShutdown"] --> Cancel["cancelAllRuns: cancel each run's context, runtime.Cancel each step"]
    Cancel --> Close["closeRuntimes: Close every adapter a configuration built, replaced ones included"]
    Close --> Runs["runsWG.Wait: run goroutines, tracker results"]
    Runs --> Audit["auditWG.Wait: audit events still being queued"]
    Audit --> Procs["endProcesses: end the service's lifetime, wait for the processes still running"]
    Procs --> Sources["sourcesCancel, sourcesWG.Wait"]
    Sources --> Notifiers["closeNotifiers: deliver what extension notifiers have queued, for at most 5 seconds"]
    Notifiers --> Sinks["stopSinks: end the outbox delivery loops"]
    Sinks --> Store["store.Close"]
    Store --> Unlock["unlockData: release inkuna.lock"]
```

The order matters. `Close` first stops accepting new work (returning `ErrClosed` immediately to new calls and waking live `RunEvents` and `Changes` streams) and marks the service closing so no new run can register. Under `ShutdownCancel` (the default, and what the desktop uses) it cancels active runs immediately, and gives their processes until `Close`'s context expires before ending them at once (`proc.Owner.Kill`), then completes the same cleanup; under `ShutdownDrain` it waits for active runs to finish until `Close`'s context expires, then cancels whatever remains and returns `ctx.Err()` after completing cleanup. Runs end before the audit queue drains and before the extension notifiers close, so what they recorded and notified last is queued. The audit queue drains and `stopSinks` flushes accepted outbox progress before in-flight calls drain and the store closes. The lock is released last, so a second Inkuna cannot open the store while this one still writes to it.

`app.Abandon` is the crash a test can cause on purpose: it closes the store and releases the lock first, and only then stops the work, so every live run stays as it was last stored for the next startup to recover ([testing.md](testing.md)).

**Extension notifiers.** An extension's notifier gets a delivery goroutine on its first notification (`extensionNotifier` in `internal/app/extension_services.go`). `closeNotifiers` takes no more notifications and lets each goroutine hand over what is queued for at most `notifierDrain`, 5 seconds for all of them together. When that runs out, the call in progress is cancelled and what is left is dropped and logged. A notification only prompts someone to look, and what it points at stays in the inbox and the run, so a notifier that is down does not get to hold up the quit for its whole backlog. A notification sent after `Shutdown` is dropped and logged. `Abandon` closes the notifiers too.

**Processes outside a run.** Every call the service makes runs under one context, its lifetime, which `New` creates and which carries the service's `proc.Owner`. `endProcesses` cancels it, which ends whatever a run did not start, such as a sign-in waiting for the person, a version probe, or a `git` command the view asked for. It then waits for them, at most `processGrace` (10 seconds), and logs any still running. A process started after that is refused with `proc.ErrClosed`. `Abandon` does the same.

**What Shutdown does not stop.** A call to an extension that missed its deadline, or that `closeNotifiers` cancelled, keeps running until the extension returns, if the extension ignores its context. That does not matter to a desktop that exits after `Shutdown`. It matters to a process that opens and closes more than one engine.

## Locks

There are two locks, and they do different jobs.

| Lock | Held by | Scope | What a second launch gets |
| --- | --- | --- | --- |
| Single-instance lock | Wails (`options.SingleInstanceLock`), keyed by `app.InstanceID`, a hash of the absolute data directory | the desktop only | It exits, and the first window is unminimised and shown (`WindowUnminimise`, `WindowShow`). |
| Data directory lock | `Service.initialize` (`lockDataDir`, `internal/filelock`), on `<data dir>/inkuna.lock` | every service | `ErrDataDirInUse`, which names the directory and `INKUNA_DATA_DIR`. |

The single-instance lock is a convenience: it brings the running window forward. The data directory lock is the guarantee: it is what keeps two Inkunas from recovering each other's runs. On Linux without a session bus, Wails's lock does nothing and the data directory lock alone refuses the second launch. Inkunas on different data directories run side by side.

`InstanceID` is also the mark every process the service starts, but a sign-in, carries in its environment (`proc.Mark`, `INKUNA_INSTANCE`), so the next startup on the same directory can tell which leftover processes are its own.

## Events

The desktop tells the view that something changed. It does not send what changed: the view reads it again through a binding. Two streams feed the same seven event names ([ADR-014](adr/014-desktop-engine-migration.md#3-events)):

| Event | Payload | Sent by | Sent when |
| --- | --- | --- | --- |
| `inkuna:runs` | a run ID, or `""` for "reload the list" | the `Changes` bridge | a run is created, changes state or round, or is deleted (`run.created`, `run.changed`, `run.deleted`) |
| | | `LocalEvents` (`run.updated`) | a step starts or finishes, a branch or worktree changes, a pull request is checked, a tracker change is applied, a story is completed, a project is removed, a task with no runs is deleted |
| `inkuna:inbox` | a decision ID, or `""` for "reload the inbox" | the `Changes` bridge | a question for a person is asked or answered (`decision.waiting`, `decision.answered`) |
| `inkuna:config` | `""` | the `Changes` bridge | the configuration is saved (`config.saved`, written once `inkuna.yaml` is replaced) |
| | | `LocalEvents` (`config.reloaded`) | the service has taken the saved configuration and reconciled the projects, so a view that read it between the two reads it again |
| `inkuna:checks` | a run ID, or `""` for "reload every run's" | `LocalEvents` (`checks.changed`) | a run's checks start or finish |
| `inkuna:check` | a check ID | `LocalEvents` (`check.output`) | a running check writes output |
| `inkuna:messages` | the thread (`taskId`, `contextId`, `agent`, `state`) | `LocalEvents` (`thread.changed`) | an A2A task changes, through the bus observer `notifyThread` |
| `inkuna:usage` | a run ID, or `""` for "reload every run's" | `LocalEvents` (`usage.recorded`) | a model call's usage is recorded |

`frontend/src/events.ts` subscribes to all seven names. Without `window.runtime` it subscribes to nothing, and each view polls instead.

**The `Changes` bridge.** `desktop.Attach`, in `OnStartup`, starts one goroutine (`followChanges`, `internal/desktop/events.go`) that subscribes to `Engine.Changes` from now and sends each notice the view follows as its event, one for one: a burst is a handful of notices per run and each listener only refetches, so they are not coalesced. A kind it does not know is skipped. It resubscribes from the cursor of the last notice it sent, so nothing is lost between subscriptions: after `ErrSubscriberBehind`, and, a second later, after any error but the engine closing. After `ErrCursorExpired` notices were lost, so it subscribes from now and then sends `inkuna:runs`, `inkuna:inbox`, and `inkuna:config` with `""` for the view to read everything again. `desktop.Close`, in `OnShutdown`, cancels it and waits for it to return before closing the engine. A notice is written in the same transaction as the change it names, so the view hears of it only once it is committed, within the stream's poll interval (100 ms).

**The rest are local events.** `Service.emit` calls the emitters added to the service. `internal/engine` adds one to every engine it builds, a hub (`internal/engine/notices.go`) that fans each notice out to its subscriptions, and `(*pkg/engine.Local).LocalEvents` serves a subscription as a typed stream of `LocalEvent`s. Nothing stores them, so a subscriber gets those from when it subscribed. A subscription keeps 1024 for a busy reader; one that cannot keep another is dropped, so the service never waits on it, and its reader gets `ErrSubscriberBehind`. `desktop.Attach` starts a second goroutine (`followLocalEvents`, `internal/desktop/local_events.go`) that sends each local event as the event the table names, with the payload the service sent before #162, and after falling behind subscribes again and sends `inkuna:runs`, `inkuna:config`, `inkuna:checks`, `inkuna:messages`, and `inkuna:usage` with no subject, so the views read again: a listener that follows one run takes an empty payload as every run (`concerns` in `frontend/src/events.ts`). A check's log is read while the check runs and again when its state changes, so it needs no word. `Close`, or the context given `LocalEvents` ending, ends a stream and wakes a `Next` waiting on it, as for `Changes`. The window's emitter sends through `wailsruntime.EventsEmit`, with the context Wails starts the window with, and drops an event sent before then, which no page is listening for yet. `pkg/inkuna` gives the service no emitter of its own, and imports neither `internal/app` nor `internal/storage` (`TestTheDesktopAppImportsNeitherTheServiceNorTheStore`).

## Methods only the window can serve

Three bindings on `internal/desktop.App` open native dialogs, through the `desktop.Dialogs` the desktop passes `desktop.New`. Without one, they return `desktop.ErrNoWindow`:

| Method | Dialog | What a caller without a window would pass instead |
| --- | --- | --- |
| `ChooseDirectory` (`internal/desktop/desktop.go`) | `Dialogs.ChooseDirectory` | the path. The view already accepts a typed one. |
| `SaveCSV` (`internal/desktop/desktop.go`) | `Dialogs.SaveFile`, then `writeExport` | the path, with the content the view built |
| `SaveCheckLog` (`internal/desktop/desktop.go`) | `Dialogs.SaveFile`, then `(*pkg/engine.Local).StoredCheckLog` | the path, with `(*pkg/engine.Local).StoredCheckLog` |

`pkg/inkuna` is the only code that imports Wails: its `window` (`pkg/inkuna/window.go`) implements the dialogs and the emitter with the Wails runtime. Opening a URL and copying to the clipboard happen in the view (`frontend/src/bridge.ts`). `TestTheHeadlessPackagesDoNotDependOnWails` (`pkg/engine/nowails_test.go`) fails when `pkg/engine` or `inkunactl` depends on Wails on Linux, macOS, or Windows, and `TestInkunactlBuildsForLinuxWithoutCgo` builds `inkunactl` for Linux with cgo off, as a server without a C compiler or GUI libraries would.

A few other bindings exist mainly for the view but are not tied to the window. `RunViewed` and `SetFileViewed` store "viewed" markers, and `RunFileExcerpt` reads context around a patch's hunks; since #133 all three are `*Local` methods with public types, as the rest of the Changes view's reads are. `RulesToYAML`, `RulesFromYAML`, `CommentTarget`, and `DocGraph` shape data for an editor or a graph. Since #140 every binding the view calls is `internal/desktop.App`'s (ADR-014): engine operations through `Engine`, local capabilities through `*pkg/engine.Local`, and each screen too large for public types as a versioned view document `*Local` serves (ADR-015), whose body the binding passes to the view as it is. Since #148 every screen too large for public types is a document, and `internal/desktop` imports neither `internal/app` nor `internal/storage` (`TestTheDesktopImportsNeitherTheServiceNorTheStore`); `pkg/inkuna` lends it nothing, and since #141 binds only it and the embedder's `Options.Bind` (`TestRunBindsOnlyTheDesktopAdapterAndTheEmbeddersOwn`). `internal/app.Service` has no method Wails binds.

## Secrets

`secrets.Resolver` reads a name from the environment first and from the secret store second. The store is the OS keychain (`secrets.Keyring`, service `ai.inkuna.inkuna`), unless an extension registers one (`Registrar.SecretStore`, wrapped with a deadline) or `WithSecrets` gives one. Only declared secrets reach a worker (`Resolver.Environment`).

The keychain is the dependency that most assumes a person at a desktop. On macOS, reading it can raise an access prompt. On Linux it needs a Secret Service on D-Bus, which a server often lacks. When a read fails, the secret is reported as unavailable rather than failing the run, and the environment still wins, so a headless host can supply every secret through the environment or a registered store.

## Notifications

`applyConfig` picks `notify.Desktop` when `inkuna.yaml` sets `desktopNotifications`, and `notify.Noop` otherwise, then adds every extension's notifier (`notifierWith`). `notify.Desktop` uses `beeep`, which runs a system command (`terminal-notifier` or `osascript` on macOS) and needs no window or app bundle. It runs on the goroutine that notified. An extension's notifier gets a bounded queue and a goroutine of its own, so it never holds up a run. Notifications are sent when a worker asks a person something (`input-required`), a review gate is waiting (`review-required`), a tracker write fails or is refused (`tracker-failed`), and a run ends (`completed` or `failed`).

## Storage ownership

One service owns a data directory at a time, and the data directory lock is what makes it the owner:

| Path | What | Owner |
| --- | --- | --- |
| `inkuna.lock` | the data directory lock | the service, from `initialize` to `Shutdown` |
| `inkuna.db` | SQLite: projects, tasks, runs, steps, events, inputs, usage, outbox | the service's `*storage.Store` |
| `artifacts/` | content-addressed blobs (`artifact.Store`) | the service |
| `inkuna.yaml` | configuration. It may sit elsewhere and be found through a locator. | written atomically by saves under `configMu` |
| worktrees | per run, where `.inkuna/branching.yaml` puts them | the run that made them, then cleanup |

**Every writer takes the lock.** Opening the store with `storage.Open` migrates its schema, so only the lock holder does it. `inkunactl` follows the same rule:

- **`tasks delete`** deletes history, so it takes the lock (`app.LockDataDir`) before it opens the store. While the app runs it fails with `ErrDataDirInUse`, names the directory, and opens nothing.
- **`sinks redeliver` and `sinks forget`** change what the outbox's sinks will be offered, so they take the lock too: the app's delivery loops never work from a state changed under them. A dead letter queued again is offered at the next start with its sink.
- **`tasks list`, `usage`, `usage export`, `sinks`, `sinks dead`, `cost`, and `diff`** only read, so they take no lock and run beside the app. They open the database with `storage.OpenReadOnly`, which uses SQLite's `mode=ro`: the driver refuses every write, and nothing is migrated. WAL lets them read while the app writes. A database whose migrations are not exactly this build's is refused (`NewerDatabaseError` or `OlderDatabaseError`) instead of being migrated under the app.

The `inkunactl workflow` commands that run workflows follow the same split ([ADR-002](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/002-foreground-cli-runs.md)): `run`, `approve`, `resume`, and `cancel` open an engine and own the run in the foreground, so beside the app they fail with `ErrDataDirInUse`, and `status`, `events`, and `decisions` read the database read-only beside it.

Records leave the machine only through the outbox and the sinks. The store is not an extension point ([extensions.md](extensions.md#storage)).

## Child processes

Inkuna starts provider CLIs (workers, planning, `mcp list`, version probes), check commands, `git`, and `gh`. Every one goes through `internal/proc`:

- **`proc.Command`** is `exec.CommandContext` with `Cancel` set to `Terminate` and a five-second `WaitDelay`. It returns a `proc.Cmd`, whose `Start`, `Run`, `Output`, and `CombinedOutput` all start the process the same way: in its process group or job, with its mark, and counted by its owner.
- **Unix:** each command runs in its own process group (`Setpgid`). `Terminate` sends `SIGTERM` to the group and `Kill` sends `SIGKILL`.
- **Windows:** each command runs in a kill-on-close job object, started suspended.
- **The owner:** a context carries a `proc.Owner` (`proc.WithOwner`). The service's lifetime carries one, so every call derived from `service.context()` has it. A command started under it carries the owner's mark and is counted until it is waited on, so `Shutdown` can wait for it. A rollback that puts back what a cancelled command left half done, such as the index after an interrupted fast-forward, runs under `proc.Cleanup`: it is not cancelled with its caller, and it starts even after `Shutdown` has closed the owner. `Owner.Kill` ends every process still running without `WaitDelay`'s grace, for a second Ctrl-C in `inkunactl`; it leaves cleanups and sign-ins alone.
- **The mark:** every process the service starts carries `INKUNA_INSTANCE`, set last so it wins over an inherited one. Workers carry it through their runtime's `Spec.Instance` too, and checks through `service.instance()`. After a crash, the next `initialize` on the same directory ends whatever still carries the mark (`proc.EndLeftOver`): `SIGTERM`, then `SIGKILL` after `leftOverGrace`.
- **Sign-ins:** `claude auth login`, `agy login`, `grok login`, `gh auth login`, and an MCP server's login (`internal/runtime/usermcp.go`) open the person's browser and wait for them. They start with `proc.Interactive`. The browser may be their child, when it was not already running, so a cancel ends the sign-in alone, they carry no mark, and on Windows they join no job. The browser stays open when Inkuna quits or crashes. A sign-in that a crash left running bills nothing, and waits out its own timeout. `Shutdown` still ends and waits for one in progress.
- **Shutdown:** `cancelAllRuns` terminates each run's steps. `closeRuntimes` then closes every adapter a configuration built, including ones a save replaced, because a call outside a run, such as planning, has no run to end it. A runtime given through `WithRuntimes` is its giver's to close. `endProcesses` ends the rest.
- **MCP servers and listeners:** Inkuna never starts an MCP server itself. A provider CLI starts the servers it was granted, inside that CLI's process group. No non-test code listens on a network port.

**What starts a process another way.** `TestOnlyProcStartsProcesses` (`internal/proc/boundary_test.go`) fails when code outside `internal/proc` calls `exec.Command`, `exec.CommandContext`, `os.StartProcess`, or `syscall.ForkExec`, or builds an `exec.Cmd`. The exceptions are listed there, each with its reason:

- `inkunactl` opening a page or the installed app, which must outlive it
- `inkunactl` running an installer attached to the terminal, which a process group of its own would stop
- the build tools (`cmd/pathcheck`, `internal/notices`) and test support (`internal/testutil`)

## Background work

There are no tickers or pollers, except the outbox's bounds and idle delivery loops, which run only in a data directory that has had a sink. `CheckPullRequests` runs only when the view asks, and skips a project read in the last few minutes unless forced.

| Goroutine | Started by | Stopped by |
| --- | --- | --- |
| a run's execution | `StartWorkflow`, `launchRound` | the run's context, `runsWG` |
| a story's tracker result, a batch of tracker changes | the run's end, an approval | `runsWG` |
| an audit event being queued | `auditChange` | `auditWG` |
| the definition-source refresh | `refreshSources`, from `Startup` | `sourcesCancel`, `sourcesWG` |
| one delivery loop per sink, and one that applies the outbox's caps every minute and its retention every hour | `startSinks`, from `initialize`. A build with no sinks starts only the second, and only while the data directory has a sink or a queued record. | `stopSinks` |
| an extension notifier's delivery | its first notification | `closeNotifiers`, from `Shutdown` and `Abandon`, within `notifierDrain` (see [Shutdown](#shutdown)) |
| a call to a policy, an identity provider, a secret store, or a sink | each call | its deadline. One that overruns is abandoned. |

## What a headless engine has to change

These are the couplings above, listed for the work that follows ([ADR-001](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/001-headless-engine-api.md)):

| Coupling | Today | The engine |
| --- | --- | --- |
| Events | Run, decision, and configuration changes: `Engine.Changes`, which the desktop translates. The rest: one emitter, which only the desktop gives | Subscribers of its own, fed whether or not a window exists |
| Wails import | Done: only `pkg/inkuna` imports it, and gives the engine its dialogs and emitter | No Wails in the engine's import graph |
| Lifecycle context | Done: no context stands for a window. Calls run under the service's lifetime, which `Shutdown` cancels | A context the engine owns, cancelled at `Close` |
| Startup errors | Returned from `engine.Open`. The desktop keeps them in `initErr` for the view | Returned from `Open` |
| Second owner | Done: every writer takes the lock, and `inkunactl`'s reads open the database read-only | Every writer goes through the lock, or through the engine |
| Secrets | Keychain by default | Unchanged: the environment or a registered `SecretStore` serves a headless host |
