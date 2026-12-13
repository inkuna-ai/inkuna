---
title: Baseline
lastUpdated: 2026-12-13
author: Brandon Manning
tags: [build, ci, storage, planning]
status: current
---

# Baseline

Thresholds for pull requests should come from measured numbers, not invented ones. `task baseline` measures Inkuna once on the toolchain CI pins ([building.md](building.md#the-toolchain)) and writes the result to [`baseline/baseline.json`](../baseline/baseline.json). The file holds coverage per package, benchmark latency and allocations, the database migrations, the run event schema, build checksums, and known flaky tests. It also records the machine, toolchain, commit, and seed they came from. This doc explains what is recorded and how, and proposes the coverage and performance thresholds the numbers support. Nothing enforces them yet; catching performance regressions in CI is a later change.

## What is recorded

| Field | What it holds | From |
| --- | --- | --- |
| `source` | The commit measured, whether tracked files other than `baseline/` had changes, and where it left `origin/main` | git |
| `machine` | OS and version, architecture, CPU, CPU count, and memory. No host or user name | `go test`'s benchmark header, `sw_vers`, `sysctl`, `/etc/os-release`, `/proc/meminfo` |
| `toolchain` | The Go and Node.js used, beside the ones CI pins | `runtime.Version`, `node --version`, `go.mod`, `.node-version` |
| `seed` | The seed every benchmark input comes from | `internal/testutil/seeded` |
| `coverage.go` | Statement coverage for every package, with critical packages marked and each package's test time | `reports/go-coverage.out` and `reports/go-test.json` from `task test` |
| `coverage.goTotal` | Statement coverage across the module | the same |
| `coverage.frontend` | Vitest's line, statement, function, and branch coverage of `frontend/src` | `reports/frontend-coverage/coverage-summary.json` |
| `testRun` | How many packages ran and their test time added up | `reports/go-test.json` |
| `benchmarks` | For each benchmark: the median, fastest, and slowest time per operation over six runs; the spread between them; and the median bytes and allocations per operation | `go test -bench -benchmem -count 6` |
| `migrations` | The newest migration, the count, and each file's SHA-256 | `storage.Migrations` and `internal/storage/migrations/` |
| `eventSchema` | `domain.RunEvent`'s contract version, its kinds, the payload keys Inkuna's own code sets, and the checksum of [`run-event.schema.json`](../baseline/run-event.schema.json) | `internal/domain` and the Go source under `internal/` |
| `artifacts` | SHA-256 of `bin/inkunactl` and of a manifest of `ui/dist`, beside the checksums the newest release published | `task build`, and `baseline/release/<tag>/SHA256SUMS` |
| `flaky` | Each known flaky test, with its package, platforms, issue, the runs it failed in, and its failure line | [`baseline/flaky.json`](../baseline/flaky.json), kept by hand |

Latency is time per operation. Cost is what each operation allocates, in bytes and in allocations. A model's token cost needs live provider runs, which offline CI never makes, so it is not part of this baseline.

## How it is measured

```mermaid
flowchart LR
  Pin["GOTOOLCHAIN=go1.26.12<br/>GOSUMDB=sum.golang.org"] --> Build["task build<br/>bin/inkunactl, ui/dist"]
  Build --> Test["task test<br/>race, coverage, reports/"]
  Test --> Bench["go test -bench<br/>-count 6, seeded inputs"]
  Bench --> Write["cmd/baseline<br/>baseline.json,<br/>run-event.schema.json"]
```

- **The pinned Go.** `task baseline` sets `GOTOOLCHAIN` to the Go in `go.mod`'s `toolchain` line, and `toolchain_test.go` holds the two together. Go downloads that version when it is missing. It also sets `GOSUMDB=sum.golang.org`, because Go only switches to a toolchain the checksum database verifies, and a machine with `GOSUMDB=off` could not otherwise run it. `cmd/baseline` refuses to write a baseline from any other Go. Node.js is not pinned for local runs, so the frontend's coverage and `ui/dist` come from the installed Node.js, which `toolchain.node` records.
- **Fixed inputs.** Every generated benchmark input comes from `seeded.Rand`, which starts from the same seed each time, so every run measures the same work. Changing the seed changes the work, so a new baseline must be recorded with it.
- **Medians over six runs.** Each benchmark runs six times. The baseline keeps the median, the fastest and slowest, and the spread between them as a percentage of the median. The spread is the noise a threshold has to allow for.
- **A complete run only.** A package that fails with no failed test, such as one whose test binary timed out, fails `task test` ([building.md](building.md#tasks)), so the baseline stops before measuring. `cmd/baseline` also refuses such a run rather than record its coverage as 0%.
- **The source.** The baseline names the commit it measured. Measure on a commit with no changes outside `baseline/`, or `source.dirty` says so. Branch commits disappear when a pull request is squash-merged, so `source.base` also records the `main` commit the branch started from.

### The benchmarks

| Benchmark | Package | What it measures |
| --- | --- | --- |
| `BenchmarkPlanEveryOwnFlow` | `internal/planner` | Planning every flow in `.inkuna/rules.yaml` for each task kind it matches, with deterministic staffing. |
| `BenchmarkMigrateAFreshDatabase` | `internal/storage` | Opening a new database, which applies all 34 migrations. |
| `BenchmarkAppendEvent` | `internal/storage` | Storing one event of a step run's timeline, from a seeded pool of 1,000 shaped like a worker's. |
| `BenchmarkLoadRoundEvents` | `internal/storage` | Loading the last 500 of a round's 2,000 events, as the run view does when it opens a round. |
| `BenchmarkRenderAPatch` | `internal/diff` | Turning a seeded 3,000-line Go file's 120-hunk patch into what the changes view shows: parsing it, highlighting both versions, and marking changed words. Git is not run. |

## The recorded baseline

Recorded on 2026-12-11 at commit `994ffd9`, which branched from `main` at `c448e54`. The machine was an Apple M3 Pro with 12 cores and 36 GB of memory, on macOS 27.0.1 with Go 1.26.12. Node.js was v24.4.1; CI pins v22.24.0.

### Coverage

The module covers **84.6%** of its 28,449 statements. The critical packages, which decide what runs and what it may touch, cover 85.8% of their 19,488. The frontend covers 84.2% of lines, 82.0% of statements, 80.9% of functions, and 78.0% of branches.

| Critical package | Coverage (%) | Statements covered | Proposed floor (%) |
| --- | --- | --- | --- |
| `internal/a2a` | 87.3 | 254 / 291 | 86 |
| `internal/app` | 84.8 | 8,305 / 9,789 | 83 |
| `internal/branching` | 83.9 | 374 / 446 | 82 |
| `internal/config` | 90.3 | 495 / 548 | 89 |
| `internal/domain` | 83.6 | 768 / 919 | 82 |
| `internal/orchestrator` | 89.0 | 316 / 355 | 88 |
| `internal/planner` | 94.4 | 536 / 568 | 93 |
| `internal/proc` | 87.0 | 100 / 115 | 85 |
| `internal/routing` | 85.0 | 51 / 60 | 83 |
| `internal/rules` | 90.0 | 996 / 1,107 | 89 |
| `internal/runtime` | 91.4 | 1,977 / 2,162 | 90 |
| `internal/secrets` | 83.7 | 72 / 86 | 81 |
| `internal/storage` | 81.2 | 1,655 / 2,037 | 80 |
| `internal/workflow` | 95.7 | 88 / 92 | 93 |
| `internal/worktree` | 81.3 | 742 / 913 | 80 |

`baseline.json` lists every other package as well. The lowest are `pkg/inkuna` (36.8%) and the root package (37.5%), which are mostly wiring the tests reach through other packages, and `internal/claude` (44.8%). `internal/baseline` is 65.5%: the parts that run git and describe the machine are exercised by `task baseline` itself rather than by unit tests.

The Go tests took 259 seconds of package time across 50 packages, under the race detector. `internal/app` alone took 132 seconds and `internal/storage` 22.

### Benchmarks

| Benchmark | Median time per operation | Spread (%) | Bytes per operation | Allocations per operation |
| --- | --- | --- | --- | --- |
| `BenchmarkPlanEveryOwnFlow` | 0.55 ms | 4.9 | 446,349 | 3,244 |
| `BenchmarkMigrateAFreshDatabase` | 16.3 ms | 7.2 | 184,651 | 1,918 |
| `BenchmarkAppendEvent` | 36.5 µs | 3.5 | 1,146 | 21 |
| `BenchmarkLoadRoundEvents` | 5.1 ms | 5.9 | 1,161,837 | 12,041 |
| `BenchmarkRenderAPatch` | 281 ms | 7.9 | 117,338,630 | 2,038,521 |

Rendering a large patch is the slowest path by far. Most of it is Chroma highlighting both 3,000-line versions, which allocates about 117 MB per patch.

### Schemas and build

- **Migrations:** 34, the newest `035_outbox.sql`. Version `022` was removed before v0.1.0, which is why the numbers have a gap.
- **Run events:** contract version 1, with eight kinds: `lifecycle`, `message`, `tool`, `file-change`, `usage`, `warning`, `error`, and `completion`. Most of a payload is the provider CLI's own stream event, sanitized, so its keys belong to that CLI version and the schema leaves the object open. Inkuna's own events set three keys: `line` (`internal/runtime`) and `trackerChange` and `trackerWrite` (`internal/app`).
- **Build checksums:** `bin/inkunactl` and the 69 files of `ui/dist`, beside v0.2.1's published `SHA256SUMS`. `artifacts.reproducible` is false. When this baseline was recorded, builds contained the build machine's paths, so the local checksums identify this build only. Builds have used `-trimpath` since ([building.md](building.md#paths-in-binaries)), and two builds of one commit in different directories on one machine now match. The flag stays false until a build on another machine, with its own C toolchain and SDK, is shown to match too.

### Known flaky tests

Each of these failed once and passed when run again. `TestEveryListedFlakyTestExists` fails when one is renamed or removed, so the list only names tests that exist.

| Test | Package | Seen on | Issue |
| --- | --- | --- | --- |
| `TestEndLeftOverEndsWhatACrashedInkunaLeftRunning` | `internal/proc` | Linux, under the race detector | [#48](https://github.com/inkuna-ai/inkuna/issues/48) |
| `TestSigningInRunsTheCLIsOwnSignIn` | `internal/runtime` | Linux | [#49](https://github.com/inkuna-ai/inkuna/issues/49) |
| `TestASecretStoreThatIgnoresItsContextStillAnswersInTime` | `internal/app` | Windows | [#50](https://github.com/inkuna-ai/inkuna/issues/50) |
| `TestEveryObserverIsToldInTheOrderRegistered` | `internal/a2a` | macOS, on a heavily loaded machine | [#52](https://github.com/inkuna-ai/inkuna/issues/52) |

`main`'s CI runs since the reports were added were checked as well. The run for #45 saw #49 on Linux and #50 on Windows. The run for #53 had no flaky tests on any platform. The measurement here had none either.

## Proposed thresholds

These are proposals, not enforced. Each is drawn from the numbers above, with room for the noise they showed.

### Coverage

- **The module** must not fall below **84%** of statements: the baseline, 84.6%, less about half a point.
- **Each critical package** must not fall below the floor in the table above: its baseline less one point, rounded down. Packages under 150 statements (`internal/proc`, `internal/routing`, `internal/secrets`, `internal/workflow`) get two points instead, because one uncovered statement moves them by about a point.
- **The frontend** must not fall below **83%** of lines, **80%** of statements, **79%** of functions, and **76%** of branches: each baseline less one point, rounded down.
- **Floors only rise.** When a new baseline is higher, the floors move up with it. A floor goes down only with a reason written into this doc in the same change.

### Performance

The numbers above come from one Apple M3 Pro, and a CI runner is a different machine. So a check should compare a change with its base, both measured on the same runner in the same job, rather than with these absolute times. These numbers set the margins:

- **Time per operation:** flag a benchmark whose median is more than **15%** slower than its base's, when `benchstat` finds the difference significant (p < 0.05). The widest spread here was 7.9%, so 15% is about twice the noise one machine showed across six runs.
- **Allocations:** flag more than **5%** more allocations per operation, or more than **10%** more bytes. Allocation counts barely move between runs, so these can be tighter than time.
- **Test time** gets no threshold yet. `internal/app` takes half of it, and its time depends on the machine's load more than on the change.

## Recording a new baseline

Run `task baseline` on a commit with no other changes, then commit `baseline/`. Record a new one when:

- the toolchain pin, a benchmark, or the seed changes;
- a change moves a number on purpose, such as a faster planner or a package with new tests;
- a flaky test is fixed (remove it from `baseline/flaky.json`) or found (add it, with its issue).

A change to `domain.RunEvent` (its fields, their docs, its kinds) or to the payload keys Inkuna sets fails `TestTheRunEventSchemaIsCurrent` until the schema is written again. `go run ./cmd/baseline -schema` writes only the schema, without measuring. `baseline.json` keeps the checksum of the schema it was recorded against until the next full baseline.

## How it is tested

`internal/baseline` tests each reader against fixed input. Coverage tests check that a block counts once and that a package that timed out is refused. Benchmark tests check medians, spreads, and the `-N` suffix. The schema tests check that every `RunEvent` field is described, which fields are required, and that the committed schema is current. Artifact tests check that a directory's checksum follows its content rather than the order its files were written, and that release listings read. The flaky tests check that every listed test exists and that the file is decoded strictly. `Write` is tested to replace both files whole. `internal/testutil/seeded` is tested to repeat its sequence. `toolchain_test.go` checks that `task baseline` measures on the pinned Go.
