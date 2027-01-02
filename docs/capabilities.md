---
title: Architecture and capabilities
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [architecture, capabilities, overview]
status: current
---

# Architecture and capabilities

Inkuna is a local-first AI agent harness—a cross-platform desktop app (Go backend with Wails v2 and a React view) plus the `inkunactl` CLI—for running multiple coding agents on one repository. Declarative repository rules (`.inkuna/rules.yaml`) turn a request into a staged workflow DAG, an orchestrator staffs each stage with a specialized agent and scores its complexity, and headless coding CLIs execute the work in isolated git worktrees behind explicit approval gates. Go validates every model decision, enforces trust boundaries, and stores structured state in SQLite alongside a content-addressed artifact store; agents communicate only through an in-process bus modelled on the Agent2Agent (A2A) 0.3 protocol.

| Area | Summary | Full doc |
| --- | --- | --- |
| Model and CLI support | Built-in Codex CLI, Claude Code, GitHub Copilot CLI, Antigravity CLI, and Grok Build; score-based model routing; declared preset and template runtimes | [Configuration](configuration.md#declaring-runtimes) |
| License and governance | Fair source under FSL-1.1-ALv2 (converts to Apache 2.0 after 2 years); CLA for contributions; `CODEOWNERS` on trust boundaries | [LICENSE.md](../LICENSE.md) |
| Sandboxing and isolation | Per-run git worktrees, read-only vs writable CLI flags, argv-only execution, stripped personal CLI config, keychain secrets | [Trust boundaries](architecture.md#trust-boundaries) |
| Memory and context | Structured Markdown handoffs (no shared transcripts), explicit byte budgets, SQLite + content-addressed artifacts, session resume, doc index | [Agents](agents.md#what-a-worker-receives) |
| Extension model | Per-step MCP grants, `.inkuna/skills` (`SKILL.md`), and Go embedding via `pkg/inkuna`, `pkg/engine`, and `pkg/extension` | [Extension API](extensions.md) |
| Path to production | Prebuilt macOS/Windows/Linux releases, `inkunactl`, windowless `pkg/engine`, durable audit/usage outbox, offline test fixtures | [The engine API](engine-api.md) |

## Model and CLI support

Inkuna invokes coding CLIs headlessly behind one runtime contract; each CLI owns its own login and Inkuna never stores provider credentials.

- **Built-in runtimes:** Codex CLI (`codex`), Claude Code (`claude`), GitHub Copilot CLI (`copilot`), Antigravity CLI (`antigravity`, which runs `agy`; [what it supports on each platform](configuration.md#antigravity-on-each-platform)), and Grok Build (`grok`, in beta; [what it supports on each platform](configuration.md#grok-build-on-each-platform)).
- **Routing and staffing:** `auto` stages are staffed by a read-only headless orchestrator call (or by TypeSafe's Jev judgment model first when `TYPESAFE_API_KEY` is set, escalating only uncertain stages to the LLM), with a deterministic Go fallback if the model is unavailable or invalid. Each agent stage receives a 1 to 10 complexity score that a versioned policy ([`policy.v2.json`](../internal/routing/policy.v2.json), overridable per runtime via `routing.bands`) maps to a model and reasoning effort; agent definitions and approval-screen edits can pin a runtime or model explicitly.
- **Declared runtimes:** Additional CLIs—such as wrappers, second installations, or CLIs backed by self-hosted models—can be declared under `runtimes:` in `inkuna.yaml` as either a **preset copy** of a built-in adapter or an **argument template** (`args`, `readOnlyArgs`, optional `writeArgs`, `stdin`, `output`). Templates must declare `readOnlyArgs`, stay read-only unless `writeArgs` is set, and reject permission-bypass flags at load and save time.

Full docs: [Configuration: declaring runtimes](configuration.md#declaring-runtimes), [Specialized agents](agents.md), [Staffing with Jev](jev.md), [What a worker's CLI loads](architecture.md#what-a-workers-cli-loads).

## License and governance

- **License:** Fair source under the [Functional Source License 1.1](../LICENSE.md) (`FSL-1.1-ALv2`), copyright Madcha LLC. Free to use, copy, modify, and redistribute for any purpose except offering a competing commercial product or service; each release converts irrevocably to the Apache License 2.0 two years after it is made available. FSL-1.1-ALv2 is not an OSI-approved open source license.
- **Contributions:** Pull requests are accepted under an [Individual CLA](../CLA.md) or [Corporate CLA](../CLA-CORPORATE.md). Contributors keep copyright while granting Madcha LLC a distribution license, and Madcha commits that every shipped contribution becomes available under Apache 2.0 within two years.
- **Security and review:** Trust boundaries and private vulnerability reporting (`security@madcha.io`) are documented in [SECURITY.md](../SECURITY.md); [`.github/CODEOWNERS`](../.github/CODEOWNERS) protects security-sensitive code on `main`; community standards follow [CODE_OF_CONDUCT.md](../CODE_OF_CONDUCT.md).

Full docs: [LICENSE.md](../LICENSE.md), [CONTRIBUTING.md](../CONTRIBUTING.md), [SECURITY.md](../SECURITY.md).

## Sandboxing and isolation

Inkuna defaults to least privilege and treats every model output as untrusted input validated in Go before it takes effect.

- **Workspace and git isolation:** Read-only stages run under each CLI's read-only mode (no edits allowed). Writable stages run in dedicated per-run git worktrees on branches named by `.inkuna/branching.yaml` (or, if a repository disables worktrees, only in a clean checkout off the base branch, one run at a time). Inkuna commits each writable step locally and never pushes automatically; GitHub writes, pushes, and pull requests stay approval-gated.
- **Process and CLI isolation:** Subprocesses are executed as argv arrays, never through `sh -c`, and permission-bypass flags are never used. By default, built-in adapters strip personal CLI configuration (hooks, auto-memory, plugins, global instructions where supported, and ungranted MCP servers) and never load a repository's `.claude/settings.json` or `.claude/settings.local.json`. Copilot runs shell commands in its OS sandbox (Seatbelt on macOS, bubblewrap on Linux), and Claude Code runs shell commands in its OS sandbox whenever a step receives MCP server secrets or user MCP servers.
- **Secrets:** Secret values live only in the OS keychain or the environment, never in YAML or SQLite. Workers start from a non-secret baseline environment and receive only the secrets declared for their runtime or agent in `inkuna.yaml`.

Full docs: [Inkuna architecture: trust boundaries](architecture.md#trust-boundaries), [Branching and worktrees](branching.md), [Configuration: secrets](configuration.md#secrets).

## Memory and context

Workers never receive another worker's raw transcript.

- **Context envelopes and handoffs:** Each step receives a structured `domain.ContextEnvelope` rendered as Markdown sections: agent instructions, objective, stage prompt, acceptance criteria, constraints, dependency summaries/decisions/risks/outputs, human responses, peer messages, selected skills, and the repository's doc index. Workers finish each turn with a structured JSON handoff validated by Go.
- **Explicit byte budgets:** Every free-text part of the envelope has a configurable byte budget (`budgets` in `inkuna.yaml`, 96 KB total by default). Overflow is truncated deterministically and archived as content-addressed `full-text` artifacts (`inkuna://artifact/<sha256>`).
- **Persistence and session continuity:** SQLite stores structured run state, A2A threads (`a2a_tasks`, `a2a_messages`), usage, costs, check outputs, and doc reads; large traces, diffs, context envelopes, and declared outputs live in a content-addressed artifact store. Multi-turn steps (human input, peer answers, permission approvals, and feedback rounds) resume the CLI's native session while its provider prompt cache is still warm, falling back to a compact digest once the cache expires.
- **Repository docs awareness:** Every agent step gets a metadata-only index of the project's docs (frontmatter and paths, never bodies), and Inkuna records which docs each worker actually reads.

Full docs: [Specialized agents: what a worker receives](agents.md#what-a-worker-receives), [Budgets](agents.md#budgets), [Continuing a worker across turns](architecture.md#continuing-a-worker-across-turns), [Data model](architecture.md#data-model), [Docs index](docs-index.md), [Feedback rounds](feedback-loop.md).

## Extension model: MCP, skills, and the Go Extension API

- **MCP servers and tracker write-back:** Machine-local MCP servers (stdio argv or streamable HTTP) are declared under `mcpServers` in `inkuna.yaml` and granted per stage or per agent with optional per-tool allowlists; a step granted none starts none, and server secrets never reach the model's prompt or shell. A runtime can also opt into specific personal CLI servers via `runtimes.<name>.userMcp` (flagged as unreviewed on the approval screen). Tracker write-back (Linear and GitHub issues) runs in Go behind `.inkuna/tracker.yaml` ceilings and review gates so tracker credentials never reach workers.
- **Skills and `.inkuna/`:** Repository skills live under `.inkuna/skills/<id>/SKILL.md` (the YAML-frontmatter Markdown shape Claude Code uses), with optional `inkuna.yaml` manifests supporting `inline` or `on-demand` delivery. Rules, agents, skills, branching, review, and tracker configs live together in `.inkuna/` and are reviewed like code.
- **Go Extension API:** External Go modules can embed Inkuna through `pkg/inkuna` (desktop composition root), `pkg/engine` (headless engine with no Wails dependency), and `pkg/extension` (usage and audit sinks backed by a transactional SQLite outbox, fail-closed refusal policies, identity providers, definition sources, custom secret stores, notifiers, and React views gated by Go capabilities). `internal/` remains private; `pkg/` is the only public contract.

Full docs: [MCP servers and tracker write-back](mcp-and-trackers.md), [The .inkuna directory](inkuna-directory.md#skills), [Extension API](extensions.md).

## Path to production

- **Shipping local and team setups today:** Prebuilt installers ship for macOS, Windows, and Linux, and `inkunactl install` / `inkunactl update` also build and update from source, verified by CI across Ubuntu, macOS, and Windows. `inkunactl` handles setup, configuration, branching, CI doc validation (`inkunactl docs validate`), usage and cost inspection, run event streams, and standalone HTML diff reports.
- **Embedding and governance:** Teams building internal distributions can embed the desktop via `pkg/inkuna` or drive the windowless engine via `pkg/engine` (`Plan`, `Revise`, `Approve`, `Start`, `Run`, `Runs`, `RunEvents`, `Changes`, `Decisions`, `Decide`, `Cancel`, `Resume`) with idempotent operation IDs and cursor-based event streaming, exporting usage and audit records through `pkg/extension`'s durable SQLite outbox.
- **Deterministic verification:** `internal/testutil` (`fakeclock`, `fakeruntime`, `fixture`) runs full workflows, crash-recovery scenarios, and benchmarks offline with no provider CLI or network.
- **In progress:** Storage is moving behind an internal interface ([ADR-009](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/009-store-behind-an-interface.md)) so non-SQLite backends can be built in, and authentication/authorization for hosted remote engines is planned before serving `pkg/engine` over a network.

Full docs: [Installing Inkuna](install.md), [The engine API](engine-api.md), [App lifecycle](lifecycle.md), [Extension API: storage](extensions.md#storage), [Testing offline](testing.md), [Building Inkuna](building.md).

## Limits

Inkuna's current boundaries, stated plainly:

- **In-process A2A only (no A2A server):** Inkuna uses the A2A 0.3 object model in process (`internal/a2a`) and can call external read-only advisors over HTTPS (`internal/a2a/remote`), but nothing listens on the network—Inkuna does not serve A2A over HTTP or accept webhooks ([a2a.md](a2a.md), [remote-a2a.md](remote-a2a.md)).
- **No remote or multi-user engine server yet:** `pkg/engine` runs locally on a single data directory under an exclusive lock (`*Local`); no engine is served across a network yet ([engine-api.md](engine-api.md)).
- **Single-machine SQLite storage:** Each installation writes to its own local SQLite database. Shared database backends are not built yet, and storage is not a public extension point; records leave the machine only through `UsageSink` and `AuditSink` ([extensions.md](extensions.md#storage)).
- **Not a container or VM sandbox:** Isolation relies on git worktrees, read-only/allowlisted CLI flags, argv-only commands, and each CLI's own OS sandbox where supported (Copilot's Seatbelt/bubblewrap sandbox, and Claude Code's sandbox when MCP secrets or `userMcp` are attached). Evaluation stage commands and unsandboxed worker shell calls run as the local OS user. Two personal CLI settings cannot be switched off by Inkuna today: Codex's global `~/.codex/AGENTS.md` and Copilot's user hooks ([architecture.md](architecture.md#what-a-workers-cli-loads)).
- **Antigravity gaps:** A step cannot have both commands and an MCP server with a secret, its commands run in no OS sandbox, its web search cannot be switched off, and Inkuna has not been checked with the real CLI on Windows ([configuration.md](configuration.md#antigravity-on-each-platform)).
- **Grok Build gaps (beta):** A step cannot have both commands and an MCP server with a secret, `userConfig` and `userMcp` are not supported, Linux requires glibc 2.28+, and Inkuna has not been checked with the real CLI on Linux or Windows, where Grok Build has no OS sandbox ([configuration.md](configuration.md#grok-build-on-each-platform)).
- **Declared template runtimes:** Argument-template runtimes cannot be granted MCP servers (`mcpServers: false`), and Inkuna cannot prove what flags outside its denylist allow ([configuration.md](configuration.md#declaring-runtimes)).
- **Extension API gaps:** `pkg/extension` is `v0` (breaking changes are allowed with release notes). Definition sources currently apply only `catalog` mode (`shared` is not applied and `enforced` fails closed), policies can only refuse (not narrow), custom tracker providers and agent runtimes are not extension points yet, and `inkunactl` does not register extensions ([extensions.md](extensions.md#what-is-not-built)).
- **Tracker write-back:** Only Linear and GitHub issues have write-back adapters; `jira` is supported for branch naming only ([mcp-and-trackers.md](mcp-and-trackers.md)).
- **No cross-task vector memory:** Context is scoped to a task's workflow, its dependencies, its repository doc index, and its warm CLI session cache; Inkuna does not maintain an automatic cross-task semantic memory store.
