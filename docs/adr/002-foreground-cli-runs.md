---
title: "ADR-002: A run started from inkunactl is owned by the foreground process, which can pause it at a review gate"
lastUpdated: 2026-12-18
author: Brandon Manning
tags: [architecture, engine, inkunactl]
status: current
---

# ADR-002: A run started from inkunactl is owned by the foreground process, which can pause it at a review gate

The issue that needs this decision: #175. It settles what [ADR-001](001-headless-engine-api.md#left-open) left to ADR-002 before `inkunactl workflow` plans, runs, approves, resumes, and cancels runs.

## Context

A run needs a process that lives as long as it does. Its workers are child processes of the engine that started them, its live state is in that engine's memory, and its stored state is in the data directory that engine holds the lock on. Today the only process that runs workflows is the desktop app, and a run lives as long as its window.

`inkunactl` is about to run workflows too, from a terminal and from CI jobs. A child process that the CLI leaves behind when it exits is not enough: nothing would own its workers, take its decisions, or recover it.

What is already true, and this record keeps:

- **One engine owns a data directory, and the lock enforces it** ([ADR-001](001-headless-engine-api.md#ownership-and-lifecycle), [lifecycle.md](../lifecycle.md#locks)). A second `engine.Open` on the same directory gets `ErrDataDirInUse`. Commands that only read open the database read-only and take no lock ([lifecycle.md](../lifecycle.md#storage-ownership)).
- **Only a review gate outlives the engine.** When an engine opens a data directory, every run that was queued, running, waiting on a question, or cancelling is marked interrupted, and its unanswered questions are cancelled (`storage.MarkInterruptedExecutions`). A run paused at a review gate is not running, so it stays paused, and approving it from a new engine carries it on (`TestARunAtItsGateWaitsThroughARestart` in `internal/testutil/fixture`).
- **A stopped run can be reopened.** A run that failed, was cancelled, or was interrupted is resumed in place from a rerun plan and its approval ([ADR-013](013-rerun-plans.md)).
- **Clean shutdown and crashes are already defined.** `Close` under `ShutdownCancel` cancels live runs and waits for their workers. After a crash, the next engine on the directory ends the workers the crashed one left running (`proc.EndLeftOver`) and marks its runs interrupted.

## Options

1. **Foreground runs.** The `inkunactl` process that starts or reopens a run opens the engine and owns the run until it ends or pauses. Nothing new to install or secure, and it is how a CI job already works: the job is the run's lifetime. A run cannot outlive the process except paused at a review gate.
2. **A detached child.** The CLI starts a background process and exits. Rejected: nothing restarts it, no one answers its questions, and on a laptop it dies with the session anyway. It is a service with none of a service's guarantees.
3. **A persistent service.** A daemon owns the data directory, and the CLI and the desktop are its clients over a local connection. Runs outlive any one client. It needs a transport, caller authentication, an install step per platform, and a rule for which runs each client may read: the work ADR-001 deferred. Worth it once runs must outlive their caller, not before.
4. **The open desktop as host.** When the app is open, the CLI hands it the run. The same transport and authentication as a service, but the run still dies when the window closes.

## Decision

**Foreground runs (option 1).** Detached runs wait for a service (option 3), which its own record will decide.

### Who owns a run

- **The process that opens the engine owns the run.** `inkunactl workflow run`, `approve`, `resume`, and `cancel` each open `*engine.Local` on the data directory, act, and, while the run is live in that process, follow it until it ends or pauses. When the process exits, it closes the engine with `Close`.
- **No process outlives the CLI.** Every worker is a child of the engine the CLI opened, and `Close` waits for them. `inkunactl` never starts a background process to carry a run on.

### Pausing at a review gate, and reopening

- **A review gate is the one checkpoint.** It is stored, it survives the process exiting, and any later engine on the directory can take its decision.
- **With a terminal, the CLI asks.** It shows the review and waits for the answer, which it sends with `Decide`. The run carries on in the same process.
- **Without one, the CLI exits paused.** With `--no-wait`, or in noninteractive mode, the CLI closes the engine when the run reaches a gate, and exits with an exit code that means paused, distinct from success, failure, and cancellation (the CLI's output contract assigns the numbers). The run stays at its gate.
- **Reopening is a new foreground process.** `inkunactl workflow approve` (or a send-back) opens the engine, decides the gate, and follows the run from there, under the same rules: to its end or to its next gate.
- **A question asked mid-step is not a checkpoint.** It cannot outlive the engine. With a terminal, the CLI asks it. In noninteractive mode, the CLI answers it from the inputs it was given, and a question none of them answers stops the run as Ctrl-C does, with a distinct exit code that says an answer was needed.

### Stopping

- **Ctrl-C cancels the run.** On the first `SIGINT`, or `SIGTERM` or `SIGHUP`, as a CI job's cancellation or a closed terminal sends, the CLI cancels the run through `Cancel` and closes the engine. The run ends cancelled with its finished stages kept, and the CLI prints how to resume it in place ([ADR-013](013-rerun-plans.md)).
- **A second Ctrl-C stops waiting.** The CLI stops waiting for workers to exit and closes the engine with an expired context, which ends them, as `Close` does at its deadline.
- **A crash is a crash.** A CLI killed outright, or a machine that loses power, leaves the run as it was last stored. The next engine on the directory, from the CLI or the desktop, ends the workers left running and marks the run interrupted. It can then be resumed in place.

### Sharing a data directory with the desktop

- **Commands that change state need the lock.** `run`, `approve`, `resume`, and `cancel` open the engine, so while the desktop is open on the same directory they fail with `ErrDataDirInUse`. The message names the directory and says to quit the app or point the CLI at another one with `INKUNA_DATA_DIR`. They never wait for the lock.
- **Commands that only read work beside the app.** `status`, `events` (including following a live run), and `decisions` open the database read-only, as the history commands do, and never migrate it.
- **The desktop is refused the same way.** While a CLI run holds the directory, the desktop's startup fails with `ErrDataDirInUse`, as a second desktop on the same directory would without the single-instance lock.

### Serving an engine

- **No engine is served outside its own process.** That holds until a service is built.
- **Host authentication and access control move to ADR-016**, set aside here: how a served engine is reached, who may connect, and which runs and events each caller may read. ADR-001 left them to ADR-002 "or a record it names"; this record names ADR-016, which is written before any engine is served beyond its process.

### Left open

| Question | Settled by |
| --- | --- |
| The exit code numbers, and the JSON shape of a paused result | [ADR-017](017-cli-output-exit-codes-noninteractive.md) |
| How noninteractive inputs name the questions and gates they answer | [ADR-017](017-cli-output-exit-codes-noninteractive.md) |
| Bounded waits, dry runs, and the test that Ctrl-C stops a run as recorded here | the issue that adds dry runs and Ctrl-C handling |
| A persistent service: its transport, install, and authentication | ADR-016 |

## Consequences

**Easier:**

- **Nothing new to install or secure.** The CLI uses the engine as the desktop does, with the same lock, recovery, and shutdown.
- **CI fits.** A job's lifetime is the run's. A job that reaches a review gate exits paused, and a later job, or a person at the desktop, approves it.
- **The state machine does not change.** Pausing is the review gate the desktop already stores, and reopening is `Decide` or a resume in place.

**Harder:**

- **A run cannot outlive its terminal except at a gate.** Closing a laptop lid or a terminal mid-step stops the run. It is resumed in place afterwards, rerunning the stage it was in.
- **The desktop and the CLI take turns on a directory.** A person who keeps the app open cannot start a run from the CLI on the same directory. They use the app, quit it, or give the CLI its own data directory.
- **A question mid-step stops a noninteractive run** unless its inputs answer it.

**What later work must keep true:**

- `inkunactl` starts no process that outlives it. `cmd/inkunactl` opens engines only through `pkg/engine.Open` and closes each one before it exits.
- A command that only reads opens the database read-only and takes no lock. A command that changes state goes through an engine.
- The exit codes keep paused, needs an answer, cancelled, failed, and succeeded apart.

**Worth revisiting** when runs must outlive the process that started them: long runs on a laptop, a server that runs work for others, or the desktop and the CLI working on one directory at once. That is ADR-016's trigger.
