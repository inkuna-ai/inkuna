---
title: "ADR-021: A run stops at its limits for active time, model calls, and estimated cost, set in inkuna.yaml"
lastUpdated: 2026-12-21
author: Brandon Manning
tags: [architecture, config, engine, cost]
status: current
---

# ADR-021: A run stops at its limits for active time, model calls, and estimated cost, set in inkuna.yaml

The issue that needs this decision: #210, for INK-48. The code follows in its own issues.

## Context

[budgets.md](../budgets.md) lists every check on a model call or a step, and finds that none of them covers a run as a whole:

- **Wall time is per call.** A step can make any number of calls. Each user answer, each round of peer replies, and each retry after an approved permission is a new call with the full `timeouts.worker`. A run is bounded only by how many steps and rounds its plan has.
- **Nothing checks spend.** Each call's usage and cost are stored when it ends ([ADR-018](018-normalized-usage.md)), but no step or run checks what it has spent before it starts another call.

A person who starts a run, or leaves one going on a server, needs a limit they can trust: the run stops, says which limit it reached, and keeps what it did.

What constrains the answer:

- **The person owns the limits.** Secrets and machine settings live in `inkuna.yaml` and the environment. What a repository carries in `.inkuna/` is reviewed like code, but it is the repository's, and a run of an untrusted repository must not raise its own limits.
- **Configuration decodes strictly.** A key Inkuna does not know is refused, so a misspelt limit is never silently ignored.
- **Cost is known only when a call ends.** Claude Code and Codex report totals in their last message, Copilot reports premium requests and no price, and a remote advisor reports nothing. A limit checked against spend can only be checked between calls.
- **Some calls have no price.** ADR-018 keeps an unknown cost as its own state, never zero.
- **Runs wait for people.** A run waits for approvals, answers, and review pauses, and a waiting run is interrupted when Inkuna stops. Hours of waiting say nothing about what a run costs.
- **The envelope's closed sets are fixed at version 1.** Adding an `outcome` or an `error.code` is a new `schemaVersion` ([ADR-009](009-store-behind-an-interface.md)). Adding a kind or an optional field is not.
- **Reservation is later work.** Reserving cost before a call starts and reconciling it after belongs to ADR-005 (INK-74). The limits here must be what that work tightens, not something it replaces.

## Options

**Which time the limit measures:**

1. **Active time.** The run's working time, without waits for a person or time Inkuna is not running.
2. **Elapsed time.** Everything since the run started. A run that waits overnight for an answer fails for waiting.
3. **Both, as two limits.** More to configure and explain, for a case nobody has asked for.

**What a project limit is:**

1. **A project's own run limits,** which replace the global ones for that project's runs.
2. **A period budget,** a cap on what all of a project's runs spend in a day or a month. It needs a reservation across runs to hold when two runs start together, which is ADR-005's.

**Where limits are set:**

1. **`inkuna.yaml`,** at the top level and for each repository, with environment overrides.
2. **`.inkuna/limits.yaml` in the repository,** bound into the approval's policy digest, which `inkuna.yaml` can only lower. A repository then picks its own ceiling.

**What an unpriced call does to a cost limit:**

1. **The run goes on and says so.** The call counts toward the call limit, and the run's cost is shown as a floor.
2. **The run stops,** since it cannot show it is under the limit. Copilot runs could then never have a cost limit.
3. **A cost limit on an unpriced runtime is refused at start.** A runtime or model's price is not always known before its first call.

## Decision

Option 1 in each case.

### The limits

A run has three limits. Each is unset, and so not a limit, unless configured:

| Key | Measures | Value |
| --- | --- | --- |
| `activeTime` | The run's active time | A Go duration above zero: `90m`, `4h` |
| `calls` | The model calls started for the run | A whole number above zero |
| `cost` | The run's reported and estimated cost, in US dollars | A decimal above zero with at most six places: `20`, `2.50`. It is read from its text, never as a float, and kept in µUSD |

```yaml
limits:
  run:
    activeTime: 4h
    calls: 400
    cost: 20.00

repositories:
  - name: web
    path: ~/src/web
    limits:
      run:
        cost: 5.00
```

- **For every run.** `limits.run` applies to every project's runs.
- **For one project.** `repositories[].limits.run` replaces the global value for that project, key by key, higher or lower. A key it leaves out keeps the global value.
- **From the environment.** `INKUNA_RUN_ACTIVE_TIME`, `INKUNA_RUN_CALLS`, and `INKUNA_RUN_COST` replace the value for every project, as `INKUNA_WORKER_TIMEOUT` does for `timeouts.worker`. Settings shows where each value came from.
- **Strict.** `limits` and `limits.run` decode strictly. An unknown key, a value at or below zero, and a cost with more than six decimal places are refused, naming the field. `limits` has no other key yet. A later limit adds its own.
- **Never in `.inkuna/`.** A repository cannot set or raise its limits. Enforced definitions (INK-117) are where an organisation sets a ceiling that `inkuna.yaml` cannot raise.

### When the limits are read

A run reads its limits when it starts and each time it resumes, and stores them with the run. The run's view document and its plan's approval screen show the limits that apply and what the run has used of each. The limits are not part of the approval's policy digest: raising a limit to resume a run that reached one must not need a new approval of the same plan.

### Active time

A run is active from when it starts or resumes until it finishes or pauses, less the time it waits for a person:

- **Left out:** a gate's wait, from `run.waiting` to its `run.decided` (an approval, a permission, an answer), and a review pause.
- **Left out:** the time Inkuna is not running. A run interrupted by a stop is active again only once it is resumed.
- **Counted:** every running step, an evaluation command included, and the time between steps.

Active time is kept with the run as it accrues, so a restart loses at most the time since it was last stored. `run.finished` gains an optional `activeMs` beside `durationMs`, which stays the elapsed time since `run.created`. Both are reported on the run, in its view document, and in `inkunactl` output.

### Calls

Every model call started for the run counts once, when it starts: each worker turn, each peer answer, each call Inkuna makes again after a runtime or MCP server failure, and each exchange with a remote advisor. A call that fails or times out still counts.

Planning calls (staffing, the title, branching, Jev) belong to the task, not to a run: they happen before the plan is approved and are bounded by `timeouts.planning`. They are reported with the task and not counted here. ADR-005 settles whether a reservation covers them.

### Cost

A run's cost is the sum of its calls' reported and estimated costs in µUSD, `CostTotal.BestMicros()`. It is checked before each call starts, against what the calls that have ended reported. A call already running is never stopped for cost, so a run can pass its limit by the cost of the calls running when it reached it. [budgets.md](../budgets.md) marks this limit **Estimated** for that reason.

A call whose cost is unknown counts toward `calls` and not toward `cost`. The run's cost is then a floor: the view document, `inkunactl`, and the stop reason say how many calls were not priced, and never show their cost as zero.

### Reaching a limit

| Limit | Checked | What stops |
| --- | --- | --- |
| `activeTime` | Continuously, while the run is active | Every running call is cancelled, as a run cancellation cancels it, with its process tree |
| `calls` | Before each call starts | The call is not started |
| `cost` | Before each call starts | The call is not started |

Whichever limit it is:

- **The stopped stage ends cancelled.** Its attempt's `stage.finished` has outcome `cancelled` and error code `cancelled`: Inkuna stopped it, as a person cancelling would. A call cancelled at the time limit keeps the usage it reported, as a timed-out call does (ADR-018).
- **The run ends failed.** A run event of a new kind, `run.limited`, is logged before `run.finished`. It names the limit and its figures, with no message:

  ```json
  {"kind": "run.limited", "limit": {"name": "cost", "max": 20000000, "used": 20410000, "unpriced": 2}}
  ```

  `limit.name` is an open set (`activeTime`, `calls`, `cost`), so a later limit adds a name without a new version. `max` and `used` are in the limit's unit: milliseconds, calls, or µUSD. `unpriced` is set only for `cost`. `run.finished` then has outcome `failed`, and the run's stored error says which limit it reached.
- **The run can be resumed.** A run stopped at a limit is resumable like any failed run. It keeps its calls, cost, and active time, so it resumes only once the limit is raised or removed, and a resume under the same limits is refused before any step starts, naming the limit.

### Where Go enforces it

The limits are checked in `internal/app`, at the three places a run starts a model call: a worker or peer turn (`runWorker`, before `startCall`), a remote advisor exchange (`serveRemoteTask`, before it sends), and resume. No runtime and no extension decides whether a limit was reached.

### As built

What #212 settled that the text above leaves open:

- **Active time follows the run's state.** It accrues while the run is `running` or `cancelling` and is kept in the store at every save of the run's state. A run is `waiting` from its first pending gate until the last is answered, so while one stage waits for a person, a stage running beside it adds no active time. Counting that stage would need a save at each stage's end, which runs do not make today. With at most two stages running at once, the limit can let a run work longer than `activeTime` only by what such a stage runs.
- **A run's limits are kept on the run** and shown with it, in the run view and on `pkg/engine.Run`, beside `elapsedMs` and `activeMs`.

What #213 settled:

- **Calls are counted on the run's row.** The store checks a call against `calls` and counts it in one statement, so calls that start together never pass the limit. A run stored before the count counts its worker and peer calls, which is all it recorded; its remote exchanges are not known.
- **The limit a run stopped at is kept on its row** until it resumes, so the save that fails the run logs `run.limited` in the same transaction as `run.finished`, and the run view, `pkg/engine.Run` (`limited`, beside `used`), and `inkunactl` show it.
- **Active time is read once a second** while a round runs, and sooner as the limit nears, so a run can work up to a second past `activeTime` before its calls are cancelled. The run does not pass through `cancelling`: that state, and `run.cancelling`, are a person's.
- **Each call is checked against the figures as they are.** Calls and cost only grow, so once a run has reached its call or cost limit every later call is refused too, and a stage running beside the stopped one ends at its next call. Only a stage whose call was refused, or that the time limit cancelled, ends `cancelled`; one that fails for its own reason beside it keeps its failure.
- **A start that stops for a sign-in holds its call for the turn asked again.** When a worker's CLI stops before the model runs because a person must sign in to an MCP server of their own, the same turn is asked again once they answer. That turn is the call the start was counted as, so it takes the count instead of another, and is still made after the limit was reached meanwhile. The count never dips while the turn waits, so a call beside it refused at the limit stays rightly refused: the run had one call left, and the waiting turn has it. A run cancelled while it waits keeps the call counted. A start that fails for a server and goes again without it counts again, as the decision says.
- **Every way of running more of a run is refused under a reached limit,** not only a resume: approving a review and requesting changes start the next steps the same way, and each would stop at its first call. The resume outlook the view reads says so, so it never offers a resume Go would refuse. Approving a last gate runs nothing, so it is never refused and its round is not watched for time: the run completes.

### What follows

INK-48 names other limits. They are not keys in `limits.run` until they are built, so strict decoding refuses them in the meantime:

| Limit | Where it goes |
| --- | --- |
| Tokens | A `tokens` run limit, checked as `cost` is. Not yet scheduled |
| Retries | Rounds are already capped by a stage's `feedback.maxRounds`. A run limit on calls Inkuna makes again is not yet scheduled |
| Bytes and artifacts | INK-83, which caps output, artifacts, and logs |
| Concurrent workers | `concurrency.maxWorkers` already caps them for each run |
| Cost reserved before a call | ADR-005 (INK-74). It turns the check before each call into a reservation, so concurrent calls cannot pass `cost` |
| A project's spend over a period | ADR-005 and the server's quotas |

## Consequences

- **A run has a bound a person can trust.** With `activeTime` and `calls` set, a run ends however many turns and rounds its steps take. With `cost` set, it ends within one call's cost of the limit, and that overshoot is documented, not hidden.
- **Waiting is free.** A run left waiting for an answer or paused at a review does not use its time. A run that should not wait at all is the business of the gates' own timeouts, which [budgets.md](../budgets.md) lists as not enforced yet.
- **Stopping is not cancelling.** A run that reached a limit ends `failed` with `run.limited` before it, so a sink, an OpenTelemetry backend, or a script tells it apart from a person's cancellation without a new outcome or error code.
- **`inkuna.yaml` gains a section, and `repositories[]` a key.** Both are public configuration. Renaming one breaks a person's file, so a later limit is added beside them, never in place of one.
- **Unpriced runtimes are only partly limited.** A Copilot run with a cost limit is bounded by its calls and active time, not its cost. The stop reason says so.
- **Revisit** when reservation (ADR-005) lands: the cost check before a call becomes a reservation, and the overshoot this record accepts should shrink to what a provider bills past its own estimate.
