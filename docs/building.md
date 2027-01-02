---
title: Building Inkuna
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [build, ci, release, config, inkunactl]
status: current
---

# Building Inkuna

A result can only be repeated if we know exactly what produced it. This doc lists the toolchain CI builds Inkuna with, the runner images it builds on, and the provider CLI versions Inkuna was last checked against. It then describes every task in [`Taskfile.yml`](../Taskfile.yml) and every job in [`.github/workflows/`](../.github/workflows/ci.yml), and what each platform needs for the desktop build.

## The toolchain

Each version is pinned in the file its own tooling reads, so `setup-go`, `setup-node`, and Go itself use the same pin. CI builds with the exact version. A local build needs only the minimum, which the install wizard and `inkunactl doctor` check ([install.md](install.md#what-it-checks)), so a newer Go or Node.js still builds. Both name CI's version beside the one installed (`prereq.GoCI`, `NodeCI`, and `TaskCI`), so a result can be compared with CI's.

| Tool | CI uses | Pinned in | Local minimum |
| --- | --- | --- | --- |
| Go | `1.26.12` | the `toolchain` line of `go.mod`, which every workflow's `setup-go` reads with `go-version-file` | 1.26, the `go` line of `go.mod` |
| Node.js | `22.24.0` | `.node-version`, which every workflow's `setup-node` reads with `node-version-file` | 22, `engines` in `frontend/package.json` |
| npm | `10.9.9` | the npm that comes with Node.js 22.24.0 | any; `npm ci` follows `frontend/package-lock.json` and never rewrites it |
| Task | `3.52.0` | `version` of `go-task/setup-task` in each workflow that runs Task | 3, the Taskfile schema |
| Wails | `2.13.0` | `go.mod`, run as `go tool wails`, and installed into `bin/` by `task bootstrap` | the same; Go builds the version `go.mod` names |
| golangci-lint, gotestsum | `2.15.0`, `1.13.0` | `tools/go.mod`, installed into `bin/` by `task lint`, `task test`, and `task bootstrap` | the same |
| Frontend packages | exact versions | `frontend/package.json` and `frontend/package-lock.json` | the same |

Go only switches up to a `toolchain` line, never down, so a Go newer than the pin builds with itself. The tools in `tools/go.mod` can need a newer Go than Inkuna does, so the Taskfile installs them with `GOTOOLCHAIN=auto`, which fetches that Go for their build alone.

### Runner images

Every job names its runner image by version rather than `-latest`, so the image changes only with a commit. They are what `-latest` resolved to on 2026-12-10.

| Runner | Used by |
| --- | --- |
| `ubuntu-26.04` | `ci.yml` on every pull request push; `docs.yml`; `provider-tests.yml`; `release.yml`'s tag check and publish |
| `macos-26` | `ci.yml` with the `ci: all platforms` label and on `main`; `release.yml`'s macOS package, Apple silicon, built universal |
| `windows-2025-vs2026` | `ci.yml` with the `ci: all platforms` label and on `main`; `release.yml`'s Windows installer |
| `ubuntu-22.04` | `release.yml`'s Linux package: the oldest Ubuntu runner, so the app needs the oldest glibc and runs on Ubuntu 22.04 and later |

### Provider CLIs

Users install the provider CLIs themselves, and Inkuna does not pin them: `inkunactl doctor` reports the version each one has. These are the versions Inkuna was last checked against, on 2026-12-10. A newer one is expected to work; when a release of one breaks Inkuna, the fix comes with the version it was checked against here.

| Provider CLI | Last checked |
| --- | --- |
| Claude Code | `2.1.332` |
| Codex CLI | `0.169.0` |
| GitHub Copilot CLI | `1.0.105` |
| Antigravity CLI | `1.6.3`, on 2026-12-23 |
| Grok Build | `2.0.31`, on 2027-01-01 |

### The baseline

These pins were recorded on `main` at `0c7f9c352380f900a52a2d1a6dd1fd2706cac30a`, the commit the baseline measurements start from.

### Changing a pin

Change the pinned file, and the table above in the same change:

- **Go**: the `toolchain` line in `go.mod` (`go get toolchain@go1.26.N`) and `prereq.GoCI`. Raising the minimum is a change to the `go` line, which `prereq.GoMinimum` follows.
- **Node.js**: `.node-version` and `prereq.NodeCI`. Raising the minimum also changes `engines` in `frontend/package.json` and its lockfile, and `prereq.NodeMinimum`.
- **Task**: `version` of `go-task/setup-task` in every workflow, and `prereq.TaskCI`.
- **A runner image**: the label in the workflow, and its row in the runner table.

`toolchain_test.go` fails the build when these drift apart. It checks that every `setup-go` and `setup-node` reads the pinned file, that every workflow sets up the same exact Task, that no job runs on a `-latest` image, that the tables here name the pinned versions and every image in use and no other, and that the pins meet the minimums the install wizard checks, and that the versions doctor and the wizard name as CI's are the pins.

## Tasks

`task --list` prints each task's description. A task with no description is internal: other tasks run it.

| Task | What it runs |
| --- | --- |
| `task bootstrap` | `go mod download`, `npm ci` for the frontend, and installs the tools in `go.mod` and `tools/go.mod` into `bin/`, never the global `GOBIN`. The tasks run Wails as `go tool wails`, which needs no install; `bin/wails` is the pinned Wails for running by hand. |
| `task deps` | `go mod download` and `npm ci` for the frontend: what CI runs before `task ci`. |
| `task doctor` | `inkunactl doctor`: the prerequisites, runtimes, and sign-ins, as JSON. |
| `task dev` | `wails dev`, the app with the frontend's development server. |
| `task fmt` | `gofmt -w .` and Prettier on `frontend/src`. |
| `task lint` | `go vet ./...`, and the same for the Windows build from macOS and Linux; golangci-lint; ESLint; Prettier's check, which fails on a file `task fmt` would change; and the TypeScript type check. |
| `task test` | Vitest with coverage, then the Go tests with gotestsum, with coverage and without the race detector. A failing Go test is run once more and listed as flaky when it then passes. A package that fails with no failed test, such as one whose test binary timed out before a test started or whose `TestMain` exited, fails the task (`cmd/testcheck`): gotestsum has no test to run again, so its rerun of the package selects none and passes. JUnit, coverage, and rerun reports go to `reports/`. |
| `task test:race` | The Go tests again, with the race detector, through gotestsum as `task test` runs them, without coverage. A test that reported a data race is not run again, so a race always fails. Each package gets twenty minutes rather than `go test`'s ten, since `internal/app` takes over eight on CI's runner. Reports go to `reports/race/`. On Windows it says it needs cgo and does nothing. |
| `task test:provider` | The tests that call a provider with real credentials, which `task test` skips: the Jev eval, with `TYPESAFE_API_KEY` (`task test:provider:jev`), one step through the installed Antigravity CLI, signed in or with `GEMINI_API_KEY` (`task test:provider:antigravity`), and one step through the installed Grok Build CLI, signed in or with `XAI_API_KEY` (`task test:provider:grok`). |
| `task baseline` | `task build`, `task test`, and six runs of each benchmark, all on the pinned Go, then writes `baseline/baseline.json` and the run event schema ([baseline.md](baseline.md)). |
| `task notices` | Rewrites `THIRD_PARTY_NOTICES` from the Go modules and npm packages the app ships. |
| `task diff RUN=<id>` | `inkunactl diff`: a run's changes as an HTML page. |
| `task build:go` | `inkunactl` into `bin/` with `-trimpath`, stamped with the version and commit, for `GOARCH` when it is set. |
| `task build` | The frontend into `ui/dist`, then `task build:go`. No native packaging. |
| `task package` | `wails build -trimpath`: the native desktop app, with `-tags webkit2_41` on Linux. Flags after `--` go to Wails. |
| `task ci:checks` | The frontend build, `task lint`, `task test`, `task build:go` and the path check on what it built, and the `examples/embed` module's vet and build: what CI's platform jobs run. |
| `task ci` | `task ci:checks`, then `task test:race`. It is the handoff gate. |

```mermaid
flowchart LR
  Frontend["build:frontend<br/>ui/dist"] --> Lint["lint<br/>vet, golangci-lint,<br/>ESLint, tsc"]
  Lint --> Test["test<br/>Vitest, Go,<br/>reports/"]
  Test --> Go["build:go<br/>bin/inkunactl"]
  Go --> Paths["cmd/pathcheck<br/>no build-machine paths"]
  Paths --> Example["build:example<br/>examples/embed"]
  Example --> Race["test:race<br/>Go with -race,<br/>reports/race/"]
```

`ui/dist` is built first because `main.go` embeds it: without it Go still compiles, but the test of the shipped page skips and the app refuses to start.

### Paths in binaries

Go records the absolute path of every file it compiles, for stack traces and debuggers, unless it builds with `-trimpath`. Every build in `Taskfile.yml` passes it, to `go build` and to `wails build`, so a binary records module paths such as `github.com/inkuna-ai/inkuna/internal/app/service.go` and `runtime/proc.go` instead of the build machine's directories. A download carries no CI runner's home directory, and two builds of one commit in different directories on the same machine are the same bytes. Stack traces name the same files and lines, by module path.

`cmd/pathcheck` fails when a binary contains the checkout it is run from, the home directory, GOROOT, the module cache, or GOPATH, with either separator. `task ci` runs it on `bin/inkunactl` on every platform, and `release.yml` on the app and `inkunactl` it packages, so a build that drops the flag fails rather than ships:

```sh
go run ./cmd/pathcheck build/bin/Inkuna bin/inkunactl
```

## CI workflows

| Workflow | When it runs | What it does |
| --- | --- | --- |
| `ci.yml` | Every pull request push and every push to `main`, unless the change touches only `docs/`, root Markdown, or `NOTICE` | `task deps` and `task ci` on Ubuntu, and on macOS and Windows with the `ci: all platforms` label or on `main`; a run summary of Go packages that failed with no failed test, skipped and flaky tests, and coverage (`.github/scripts/test-summary.sh`); the reports as an artifact; then `inkunactl install`, `update`, and `update --rollback` into a temporary home. |
| `docs.yml` | A change to `docs/`, root Markdown, or `NOTICE` | The docs' frontmatter and links (`go test ./internal/docs/`), the sample in [ci.md](ci.md), and their Mermaid diagrams. On `main` it then rebuilds docs.inkuna.ai. |
| `release.yml` | A `vX.Y.Z` tag on `main`, or a pull request that changes how downloads are made | Checks the tag, packages the app and `inkunactl` on each platform, checks that neither contains the runner's paths ([below](#paths-in-binaries)), and on a tag publishes them with `SHA256SUMS` and build attestations ([install.md](install.md#downloading-a-release)). |
| `provider-tests.yml` | By hand, from the Actions tab | The Jev eval, with the `TYPESAFE_API_KEY` repository secret, the Antigravity step on the current `agy` release, with `GEMINI_API_KEY`, and the Grok Build step on the current `grok` release, with `XAI_API_KEY`: a job each, so one runs without another's secret. |

## Desktop build requirements

`task package` builds the app with Wails, which needs each platform's web view and toolchain. The install wizard checks these and offers to install what is missing ([install.md](install.md#what-it-checks)).

| Platform | Needs | CI installs |
| --- | --- | --- |
| macOS | Xcode Command Line Tools, for cgo and the WebKit framework | nothing; the image has them |
| Linux | a C compiler, GTK 3, and WebKitGTK 4.1, built with `-tags webkit2_41` | `libgtk-3-dev` and `libwebkit2gtk-4.1-dev` with apt |
| Windows | the WebView2 runtime; NSIS for the installer (`task package -- -nsis`) | NSIS with Chocolatey in `release.yml`; the image has WebView2 |

`task build` needs none of these: `inkunactl` and the frontend build anywhere Go and Node.js do. The race detector needs cgo and a C compiler, which macOS and Linux already have for the app, so `task test:race` does nothing on Windows. It makes the Go tests about ten times slower, so CI runs it in a job of its own on Ubuntu, beside the platform jobs, rather than in each of them: a data race is in the Go code, not the platform.
