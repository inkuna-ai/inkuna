---
title: Testing offline
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [build, ci, engine, runtime]
status: current
---

# Testing offline

Inkuna's tests run whole workflows with no provider, no provider CLI, and no network, the same way on every machine and every run. Three packages under `internal/testutil` make that possible. `fakeclock` is a clock the test controls, `fakeruntime` is an agent runtime that answers as the test scripts it, and `fixture` starts Inkuna's service on them the way the desktop starts it, in a data directory of the test's own. The scheduler's invariants, recovery after a crash, and the benchmarks are all tested on these.

## The pieces

```mermaid
flowchart LR
    Test["a test"] -->|"New, Plan, Start, WaitFor,<br/>Restart, Crash"| Fixture["fixture.Fixture"]
    Test -->|"On(step, Reply...)"| Fake["fakeruntime.Runtime"]
    Fixture -->|"app.New(dataDir, WithClock,<br/>WithRuntimes, WithConfiguration,<br/>WithSecrets, WithEnvironment), Startup"| Service["app.Service"]
    Service -->|"Start(RunRequest)"| Fake
    Fake -->|"Advance(Delay)"| Clock["fakeclock.Clock"]
    Service -->|"now(), newID()"| Clock
    Service --> Store["storage.Store<br/>(WithClock)"]
    Service --> Bus["a2a.Bus<br/>(WithClock)"]
    Store --> Clock
    Bus --> Clock
    Fixture -->|"git init, rules.yaml"| Repo["test repository"]
    Fixture --> Data["test data directory<br/>inkuna.db, inkuna.yaml, worktrees"]
```

| Package | What it is | Used by |
| --- | --- | --- |
| `internal/clock` | `Clock`, the interface every stamp, ID, and time-based decision reads, and `System`, the process's own strictly increasing clock | `internal/app`, `internal/storage`, `internal/a2a`, `internal/orchestrator` |
| `internal/testutil/fakeclock` | A `Clock` that starts at a fixed instant (`Start`), moves a nanosecond per read (`Step`), and otherwise moves only when told (`Advance`) | `fakeruntime`, `fixture`, and tests that stamp records |
| `internal/testutil/fakeruntime` | An in-process `runtime.AgentRuntime`: replies scripted per step, usage, errors, files, blocking, and delays on the fake clock | every test in `internal/app`, and `fixture` |
| `internal/testutil/fixture` | A whole offline Inkuna: repository, data directory, service, restart, and crash | scenario tests, and the work that builds on them |
| `internal/testutil/fakecli` | Shell scripts that stand in for a provider CLI, for the tests of the real `runtime` adapters | `internal/runtime`, and the CLI tests in `internal/app` |
| `internal/testutil/seeded` | Generated benchmark inputs from one fixed seed ([baseline.md](baseline.md#how-it-is-measured)) | benchmarks |

## The clock

Every record Inkuna writes is stamped by one `clock.Clock`, and every ID it makes from the time comes from the same clock. That covers the service (`Service.now` and `Service.newID`), its store (`storage.WithClock`), its A2A bus (`a2a.WithClock`), and the orchestrator's planning calls (`orchestrator.Options.Clock`, `Jev.Clock`). The decisions that compare its own times read it too: whether a session's prompt cache is still warm, and whether a pull request check is recent. Whether origin was fetched recently compares with the time git dated its last fetch, so it reads the real time. Inkuna itself passes no clock, and each of these falls back to `clock.System`.

Given a clock, the bus makes its task, message, and artifact IDs from it rather than at random, so they repeat too.

`fakeclock` moves one nanosecond on each read, so two reads never return the same time and IDs stay unique, as `clock.Clock` requires. Otherwise it moves only when told to. A fake runtime's `Reply.Delay` advances it, so a stage that takes an hour takes an hour in the run's records and no time in the test.

Inkuna reads the clock from several goroutines. A worker finishing a task and the run that waits on it both read it, and so does the bus saving the task. So the order of reads, the nanoseconds of a stamp, and the IDs made from it can differ between two runs of the same test. A run makes far fewer than a million reads, so its stamps and durations to the millisecond are the same on every run. `TestTheSameScriptRecordsTheSameRun` holds the fixture to that.

Context deadlines and timers still use real time. They bound how long the test waits, not what the run records.

## The fake runtime

`fakeruntime.Runtime` answers each call in the test's process. Its zero value completes every call: a read-only one with a handoff that says it looked and changed nothing, a writable one with no output. A step's calls are scripted by the step's ID:

```go
offline.Runtime.
    On("implement",
        fakeruntime.Reply{Err: errors.New("tests failed"), Usage: domain.Usage{InputTokens: 9000}},
        fakeruntime.Reply{Files: map[string]string{"feature.go": "package feature\n"}, Delay: 40 * time.Minute}).
    On("review", fakeruntime.Reply{Handoff: &domain.HandoffResult{Status: "completed", Summary: "Looks right"}})
```

The first call gets the first reply, the next the next, and the last reply answers every call after it. `On` with no reply scripts one empty reply. A call is a step's when its run ID is the step's ID or ends with it after `-` (round 1) or `.` (a later round), and the longest matching ID wins. Planning's calls are named at the start of their run ID instead, and are scripted by those names (`fakeruntime.PlanningCalls`): `orchestrator` staffs the plan's stages, `title` titles its task, and `branching` proposes a branching configuration.

| `Reply` field | What the call does |
| --- | --- |
| `Handoff`, `Output` | Returns the handoff, with the contract version filled in, or the raw output as given |
| `Usage`, `Model`, `Acted` | Reports them whether the call fails or not, as a real runtime does |
| `Err` | Fails the call |
| `Delay` | Advances the runtime's `Clock` by that much |
| `Files` | Writes each file into the call's working directory, so a writable step leaves a change to commit |
| `Block` | Waits until the call is cancelled, as a step still running when a person stops the run or Inkuna crashes |
| `Session`, `CacheFor` | Names the session and how long its prompt stays cached from the end of the call |
| `Denials` | Reports tool calls the runtime refused |

`Handle` answers every call before the script, for a test that decides by anything in the request. `Wait` makes an unscripted call block, `Resume` reports that the runtime can continue a session, and `Started` and `Calls` say what the runtime was asked. The events it sends carry no timestamp, so Inkuna stamps them with its own clock.

## The fixture

`fixture.New(t, fixture.Options{})` sets up the following, and shuts the service down when the test ends:

- A git repository on `main`, holding `.inkuna/rules.yaml` and any other files given. Its one commit has fixed dates, so its hash is the same on every run.
- A data directory of the test's own.
- A service started on them the way the desktop starts it (`app.New`, then `Startup`). Startup takes the directory's lock, ends workers a crash left running, opens the store, and marks the runs that were live interrupted.
- The repository, added as a project.

The service is given:

| Option | Why |
| --- | --- |
| `app.WithClock` | The fixture's fake clock stamps everything. |
| `app.WithRuntimes` | The fake runtime answers for Codex and Claude, and stays in place when the service saves `inkuna.yaml`. |
| `app.WithConfiguration` | The configuration comes from the data directory's own `inkuna.yaml`, never from `INKUNA_CONFIG` or the default location, so a person's own file is never read. The fixture builds it with `config.FromFileIn` and an empty environment. |
| `app.WithSecrets` | Secrets are kept in an empty in-memory store, so no keychain is read. |
| `app.WithEnvironment` | The service reads an empty environment instead of the process's. That covers secrets, which the environment overrides, and `inkuna.yaml`'s overrides when a save builds the configuration again. No key a person exported is used, so no call, such as one to Jev, leaves the machine, and no setting of theirs, such as a timeout or the orchestrator's runtime, changes the run. |

Planning takes the deterministic fallback unless `Options.Orchestrated` turns the orchestrator on. Then the fake runtime answers planning's calls too, as scripted by their names.

Without `Options.Rules` a fixture plans implementation tasks with `fixture.FanOutRules`:

```mermaid
flowchart LR
    implement["implement<br/>worktree-write"] --> security["security<br/>read-only"]
    implement --> tests["tests<br/>read-only"]
    security --> approval{{"approval<br/>review gate"}}
    tests --> approval
    approval --> document["document<br/>worktree-write"]
    document --> done{{"done<br/>approval"}}
```

| Method | What it does |
| --- | --- |
| `Plan(objective)` | Plans an implementation task under the project |
| `Start(plan)` | Approves the plan as planned and starts its run |
| `WaitFor(runID, state)`, `WaitForStep(runID, stepID, state)` | Waits on the test's own clock, for up to `fixture.Wait`, and fails the test if the run ends in another state |
| `Restart()` | Quits the service as a person would, which cancels its live runs, and starts it again on the same data directory |
| `Crash()` | Ends the service as a crash would, then starts it again. See below. |

`Crash` calls `app.Abandon`. That closes the store and gives up the data directory's lock before it ends anything, so each live run stays as it was last stored. Only then does it stop the runs' work, which can no longer record anything. The next start marks those runs interrupted, as it would after a real crash. `Abandon` is a function rather than a method, so Wails does not bind it to the desktop view. The old service logs that its store is closed as its runs end, which is expected.

Tests that use the fixture live outside package `app`, which it imports. The scenarios in `internal/testutil/fixture/scenarios_test.go` cover:

| Test | What it shows |
| --- | --- |
| `TestStagesFanOutAndJoinAtTheReviewGate` | The reviews start only after the change is made, the gate waits for both, and the stage after it runs only once a person approves. |
| `TestUsageAndCostAddUpOverTheRun` | Each stage's call is recorded with its usage, its estimated cost, and its duration on the fake clock, and the run and the task add them up. |
| `TestARunACrashInterruptedResumes` | A crash while a stage runs leaves the run interrupted after the next start, and resuming it runs the stage again and carries on to the gate. |
| `TestARunAtItsGateWaitsThroughARestart` | A run waiting at its review gate is still waiting after a restart, and the approval given then finishes it. |
| `TestTheSameScriptRecordsTheSameRun` | Two fixtures given the same script record the same run, to the millisecond. |
| `TestAnOrchestratedFixtureScriptsPlanningsCalls` | With the orchestrator on, planning's calls are scripted by name, the task takes the scripted title, and a failed staffing call leaves the fallback to staff the plan. |

Most tests in `internal/app` still build their service directly (`workflowTestService`), on a store and a fake runtime without the startup. Those that restart use `restarted`, which shares the store and skips startup. A test of what startup recovers belongs on the fixture.

## Recorded CLI output

`TestEveryCommandsOutputIsRecorded` (`cmd/inkunactl/recorded_output_test.go`) runs every `inkunactl workflow` command on the fixture, as a script would, and compares all it prints with `cmd/inkunactl/testdata/cli`. It fails when a command has no recording, when a status has none, and when a recording is of nothing. `TestTheOtherJSONOutputIsRecorded` does the same for `sinks`, `version`, and `run manifest` in `testdata/other`.

What differs between two runs is replaced first: IDs and hashes are numbered as they appear, and times, paths, models, versions, and the user's name become placeholders. A plan's `document` is left out, since `pkg/engine` records its keys.

A failure means scripts would read something else. Check [Compatibility](cli.md#compatibility) for whether the change raises `schemaVersion`, then record it and review the difference:

```sh
go test ./cmd/inkunactl -run OutputIsRecorded -update-contract-golden
```

For a new command, add a script to `recordedScripts`.
