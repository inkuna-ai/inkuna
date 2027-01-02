---
title: Where budgets are enforced
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [runtime, engine, context, cost]
status: current
---

# Where budgets are enforced

A step carries a `domain.Budget`: a wall time, a number of model turns, an output size, and a cost. `inkuna.yaml` adds per-stage timeouts and the context envelope's byte budgets. Not all of these stop anything. Some are handed to a CLI that honours them, some only change what Inkuna records, and some are stored on the step and never read. This document lists, for each path a model call or a step takes, which checks exist and what each one does, so that run and project limits are built on what actually holds. The tests named under [Tests that keep these](#tests-that-keep-these) fail when a control listed as enforced stops being enforced.

## How a check is marked

| Mark | Meaning |
| --- | --- |
| **Hard** | Inkuna stops the call or step, or refuses to start it, and the step fails with a reason. |
| **Estimated** | Something stops the call, but against a figure it estimates rather than one it measured, so the limit can be passed by the error in the estimate. |
| **Reported** | Inkuna notices the limit was passed and records it, a warning on the timeline or a cut log, but the call goes on. |
| **Not enforced** | The value is set and stored on the step, but nothing reads it, so it neither stops nor reports anything. |
| **None** | There is no check of this kind on the path. |

## Where a step's budget comes from

```mermaid
flowchart LR
    Task["TaskSpec.Budget<br/>wall time = timeouts.worker,<br/>4 MiB output"] --> Rules["rules: Flow.Workflow"]
    Rules -->|"agent: the task's, wall time at most 30m<br/>script: 5m<br/>other kinds: 15m"| Configure["app: configureWorkflow"]
    Configure -->|"script: timeouts.planning<br/>agent: timeouts.worker, 4 MiB output<br/>evaluation: timeouts.verifier<br/>approval, human input: timeouts.approval"| Planner["planner: applies the agent's maxTurns"]
    Planner --> Approval["approval: Restaff clears maxTurns,<br/>then the new agent's applies"]
    Approval --> Step["WorkflowStep.Budget"]
    Step -->|"worker turns"| Request["runtime.RunRequest.Budget"]
    Step -.->|"peers: 600s, 2 MiB,<br/>the peer agent's maxTurns"| Request
```

`rules.Flow.Workflow` gives each stage a starting budget, and `configureWorkflow` (`internal/app/workflow.go`) then replaces each wall time with the matching `timeouts` value from `inkuna.yaml`, so the configured timeout is what a step carries. The planner sets `MaxTurns` from the agent definition's `maxTurns` (`internal/planner`), and an agent changed at approval takes its own. `MaxCostCents` is never set by planning, `inkuna.yaml`, or the engine API: only a hand-built plan carries one.

## By call path

Wall time, turns, output, cost, and context are the five budgets. A cell names the check and its mark.

| Path | Wall time | Model turns | Output | Cost | Context |
| --- | --- | --- | --- | --- | --- |
| Worker turn, Claude Code | **Hard**, per call: `timeouts.worker` | **Hard**: `--max-turns` from the agent's `maxTurns`, unlimited when unset | **Reported**: events stop being kept past 4 MiB | **Estimated**: `--max-budget-usd`, only when `MaxCostCents` is set, which planning never does. Otherwise **Reported** after the call | **Hard**: envelope budgets, and the 128 KiB argument limit for CLIs that take the prompt as an argument |
| Worker turn, Codex | **Hard**, per call | **None**: `maxTurns` is not passed | **Reported** | **Reported** after the call | **Hard**, as above |
| Worker turn, Copilot | **Hard**, per call | **None** | **Reported** | **Reported** after the call | **Hard**, as above |
| Worker turn, Grok Build | **Hard**, per call | **Hard**: `--max-turns` from the agent's `maxTurns`, unlimited when unset | **Reported** | **Reported** after the call | **Hard**, as above |
| Worker turn, declared template | **Hard**, per call | **None**: no placeholder carries it | **Reported** | **Reported** when its output format carries usage | **Hard**, as above |
| Peer answer | **Hard**: 600 seconds | **Hard** on Claude Code and Grok Build when the peer agent sets `maxTurns`, **None** elsewhere | **Reported** past 2 MiB | **Reported** after the call | **Hard**, as above |
| Planning: staffing, title, branching | **Hard**: the whole of planning gets `timeouts.planning`, and so does each call in it, but a title, which has a fallback, gets at most a minute and half of what is left | **Hard** on Claude Code and Grok Build when `orchestrator.maxTurns` is set | **Reported** past 4 MiB, 64 KiB, and 1 MiB | **Reported** after the call | **None**: the request is not budgeted |
| Planning: Jev | **Hard**: 30 seconds an attempt, three attempts, inside `timeouts.planning` | **None** (one request) | **Hard**: a response is read up to 4 MiB | **Reported**: the tokens Jev reports are stored after the call | **None** |
| Remote A2A advisor | **Hard**: the step's wall time ends the exchange and cancels the remote task | **None** | **Hard**: past 4 MiB read for one task, the task fails | **None**: remote usage is not ingested | **None**: the handoff sent is purpose-built, not budgeted |
| Evaluation command | **Not enforced**: `timeouts.verifier` is stored on the step, and a command runs until it exits or the run is cancelled | n/a | **Reported**: the kept log is cut at `checks.logBytes` (1 MiB) and the command goes on | n/a | n/a |
| Script (repository profile) | **Not enforced**: `timeouts.planning` is stored on the step | n/a | n/a | n/a | n/a |
| Human input | **Not enforced**: `timeouts.approval` is stored on the step, and the step waits until answered or cancelled | n/a | n/a | n/a | n/a |
| Approval, review pause | **Not enforced**: `timeouts.approval` is stored on the step | n/a | n/a | n/a | n/a |

### Wall time

A runtime call (`commandRuntime.Start`, `internal/runtime/runtime.go`) runs under `context.WithTimeout` of the request's `WallTimeSeconds` and refuses a request without one. At the deadline `proc.Command` ends the CLI's whole process tree and the call's outcome is `timed-out`, with the usage it reported so far kept (ADR-018). A worker whose step has no wall time gets 30 minutes.

The wall time is per call, not per step. A step's worker can take any number of turns: each answer from the user, each round of peer replies, and each retry after a permission is approved is another call with the full wall time, and the time the step waits for a person is not counted at all. What covers a run from start to end is its `activeTime` limit, under [Run limits](#run-limits); nothing covers one step.

Steps that are not model calls are not held to theirs. `executeEvaluationStep`, `executeProfileStep`, and `executeHumanInputStep` (`internal/app`) run under the run's context, which only cancellation ends.

### Model turns

`MaxTurns` reaches Claude Code and Grok Build, as `--max-turns`. Claude Code ends a call that reaches it with an `error_max_turns` result, and Grok Build with a max-turns error, failing the step like any error result. Codex, Copilot, and Antigravity have no such flag, and a declared template has no placeholder for one, so on those runtimes an agent's `maxTurns` is silently dropped and the call's wall time is the only bound. Turns of a step (calls, as above) are never capped.

### Output

`MaxOutputBytes` (4 MiB for a worker, 2 MiB for a peer, 4 MiB when a request sets none) bounds what Inkuna records, not what the worker does. Past it, one `output-budget` warning goes on the timeline, Inkuna stops keeping the worker's events, and it keeps reading stdout so the worker is never blocked and its result, usage, and session are still taken. Stderr has the same rule at 256 KiB (`stderr-budget`), and a stdout line longer than 4 MiB is skipped with a warning. The same pattern holds for an evaluation command's log (`checks.logBytes`).

The two hard output limits are on reads from outside: the remote A2A client fails a task that sends more than `MaxTaskBytes` (4 MiB), and the Jev client reads at most 4 MiB of a response.

### Cost

No budget in Inkuna stops a single call on what it measured. Each call's usage and cost are stored when the call ends ([usage accounting](architecture.md#usage-accounting), [cost accounting](architecture.md#cost-accounting)) and shown per task and per run, which makes cost **reported** on every path that reports usage. The one stop inside a call is Claude Code's own `--max-budget-usd`, which Claude Code checks against its own estimate of the price; it is sent only when a step's `MaxCostCents` is set, and nothing Inkuna plans sets it. A call already running is never stopped for cost. A run's `cost` limit is checked before each call starts, under [Run limits](#run-limits).

### Run limits

A run's limits ([ADR-021](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/021-run-limits.md), [configuration.md](configuration.md)) bound the run as a whole, across its stages, turns, and rounds. Go checks them in `internal/app` (`limits.go`), and no runtime or extension decides whether one was reached:

| Limit | Checked | What stops | Mark |
| --- | --- | --- | --- |
| `activeTime` | Once a second while the run's round runs (`watchActiveTime`), and sooner as the limit nears | Every running call is cancelled with its process tree, as a cancellation cancels it, keeping the usage it reported | **Hard**, within the poll. Active time grows only while the run is `running` or `cancelling`, so a stage running beside one that waits for a person adds none ([ADR-021](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/021-run-limits.md#as-built)) |
| `calls` | Before each worker turn, peer answer, call made again after a runtime or MCP server failure, and remote advisor exchange (`admitCall`) | The call is not started | **Hard**: one statement checks and counts each call (`Store.CountCall`), so calls that start together never pass it |
| `cost` | Before each of the same calls, against what the run's calls that ended reported or were estimated to cost (`Store.RunCost`) | The call is not started | **Estimated**: calls running when the run reaches it finish and add their cost, and a call with no known cost is not counted, so the run's cost is a floor and the stop says how many calls it could not count |

Whichever limit stops it, the stage it stopped ends `cancelled` with code `cancelled`, the run logs `run.limited` with the limit's name and figures before its `run.finished`, whose outcome is `failed`, and its stored error names the limit. Planning calls belong to the task and are not counted. The run's view document, its plan's approval screen, the run view, and `pkg/engine.Run` (`limits`, `used`, `limited`) show each limit beside what the run used of it. A run stopped at a limit keeps what it used, and a resume, an approval, or a request for changes that would run more of it under a limit it has reached is refused before any step starts, naming the limit.

### Context

The context envelope's byte budgets (`budgets` in `inkuna.yaml`, `domain.ApplyBudgets`) are **hard**: each part over its budget is cut with a note naming where its full text is, the envelope is cut further while it is over `budgets.envelope`, and one that cannot fit even then is refused with `ErrOverBudget` before any call starts ([agents.md](agents.md#budgets)). A turn that resumes its session is sent only the new answers and peer replies, under the same budgets. A runtime that takes its prompt as a command-line argument refuses one over 128 KiB (`MaxArgumentBytes`) before the CLI starts.

What none of these measure is tokens. Nothing checks a prompt against the model's context window, and a resumed session grows inside the CLI, which decides for itself when to compact. The planning request and a remote advisor's handoff have no byte budget.

## Gaps

These are what the tables mark **Not enforced** or **None** where a limit is expected. None of them is built yet:

- Evaluation commands, the profile step, human input, and the review pause ignore the wall time `timeouts.verifier`, `timeouts.planning`, and `timeouts.approval` put on them. A hung check holds its run until someone cancels it, or until `inkunactl`'s `--timeout` does for a run it follows ([cli.md](cli.md#time-limits)).
- A step has no limit as a whole: only each call has a wall time, and the turns of a step are uncapped. A run's limits ([Run limits](#run-limits)) bound the steps of a run together, but only once a person sets them: every limit is unset unless `inkuna.yaml` or the environment configures it.
- An agent's `maxTurns` does nothing on Codex, Copilot, Antigravity, or a declared template.
- No cost is reserved before a call: `MaxCostCents` reaches only Claude Code, as its own estimate, and nothing sets it, and a run's `cost` limit is checked against what calls that ended cost, so calls running together can pass it. ADR-005 is to reserve it. A call whose runtime reports no cost and whose model has no price, as on Copilot without a premium request price, is not held to a cost limit at all.
- No check counts a prompt's tokens against the model's context window.

## Tests that keep these

| Control | Test |
| --- | --- |
| A call ends at its wall time, keeping its usage | `TestFailedAndTimedOutRunsKeepTheirUsage` (`internal/runtime`) |
| `--max-turns` and `--max-budget-usd` reach Claude Code | `TestProviderArgumentsEnforceSafety` (`internal/runtime`) |
| Output and stderr past their budget are reported, and the worker still finishes | `output_budget_test.go` (`internal/runtime`) |
| Each stage kind's starting budget | `TestEachStageKindStartsWithItsBudget` (`internal/rules`) |
| `timeouts` stamped on each stage kind | `TestPlanningStampsEachStageItsConfiguredTimeout` (`internal/app`) |
| An agent's `maxTurns` on its step, and cleared when it is replaced | `planner_test.go` (`internal/planner`) |
| Every worker turn carries the step's budget; a peer its own | `TestEachWorkerTurnAndPeerCallCarriesItsBudget` (`internal/app`) |
| Staffing, title, and branching calls carry their budgets | `TestEachPlanningCallCarriesItsBudget` (`internal/orchestrator`) |
| A remote advisor step ends at its wall time and cancels the remote task | `TestARemoteStepEndsAtItsWallTime` (`internal/app`) |
| A remote task that sends too much fails | `client_test.go` (`internal/a2a/remote`) |
| Envelope budgets cut, then refuse | `budget_test.go` (`internal/domain`), `budgets_test.go` (`internal/app`) |
| A run stops at its call limit without starting the call past it, logs `run.limited` for a sink, and resumes only once the limit is raised | `TestARunStopsAtItsCallLimitAndResumesOnceItIsRaised` (`internal/app`) |
| A remote advisor exchange counts toward the call limit | `TestARemoteExchangeCountsTowardTheCallLimit` (`internal/app`) |
| A run stops at its cost limit, with unpriced calls shown as a floor and never as zero | `TestARunStopsAtItsCostLimitWithUnpricedCallsShownAsAFloor`, `TestUnpricedCallsDoNotReachACostLimit` (`internal/app`) |
| A run stops at its active time limit, cancelling its running call and keeping its usage | `TestARunStopsAtItsActiveTimeLimitCancellingItsCall` (`internal/app`) |
| Calls that start together never pass the call limit | `TestCountCallAdmitsNoMoreThanItsLimitWhenCallsStartTogether` (`internal/storage`) |
| `run.limited` comes just before a failed `run.finished` | `TestAFailedRunStoppedAtALimitLogsRunLimitedBeforeItsEnd` (`internal/storage`) |
