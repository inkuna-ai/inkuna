---
title: "ADR-015: The screens the desktop reads and edits are versioned view documents on *Local"
lastUpdated: 2026-12-18
author: Brandon Manning
tags: [architecture, engine, desktop]
status: current
---

# ADR-015: The screens the desktop reads and edits are versioned view documents on *Local

The issue that needs this decision: #148 (part of #125). It settles how the reads [ADR-014](014-desktop-engine-migration.md) left on the lent service become public, so `internal/desktop` can stop importing `internal/app` before #141.

## Context

Since #140 every binding the view calls is `internal/desktop.App`'s, but about 58 of them still read through the service `pkg/inkuna` lends the adapter (`desktop.Lend`), and the plan screen's extras still come through a context handoff in `internal/engine` (`WithPlanView`). ADR-014 lists them, issue by issue:

- the run detail, the run list, and the inbox: runs, a run's task, a step's context, artifacts, rounds, failure, review, resume, messages, threads (#132);
- the rerun and plan screens (#130, #131);
- where a new comment goes (#133), usage and cost (#134), the tracker-shaped writes (#135);
- `inkuna.yaml` and runtimes (#136, #137);
- agent definitions, remote agents' cards, and the catalog (#138);
- rules and the stage library (#139);
- the docs graph and the Dashboard (#140).

Their types are the largest in the app: `config.File`, `rules.Document`, `agent.Definition`, the run view with each step and event, A2A tasks and messages, the context envelope and handoff a step received, and the orchestrator's staffing decision. Together they pull in about 40 internal types, several of which change with almost every feature.

Two things already hold:

- **Plans are a summary and a document** ([ADR-010](010-engine-public-types.md#plans)). A plan's document is the task and workflow as Inkuna stores them, as versioned JSON, and its fields are not promised one by one.
- **The view reads JSON.** `frontend/src/types.ts` is the view's own typed reading of what Go sends. The view never sees Go's types, only their JSON.

`pkg/inkuna/publicapi_test.go` forbids any `pkg/` package from naming an `internal/` type, so whatever the desktop reads must be public.

## Options

**1. Typed public mirrors of every view.** Each of the ~40 types gets a public twin in `pkg/engine`, converted field by field, as #133–#140 did for small types. It gives other callers Go types, but freezes `config.File`, `rules.Document`, and the run views as public API: each later field is a public change, and every feature that touches a screen touches `pkg/engine`.

**2. Typed mirrors for read-only views, documents for editors.** About 30 types for runs, threads, rounds, usage, and the Dashboard, and documents for `inkuna.yaml`, rules, agents, and the catalog. Less frozen than option 1, but the run views are the ones that change most.

**3. Versioned view documents** (chosen). Each screen's read returns a document: its kind, its shape's version, and the view's JSON. An editor sends a document of that kind back. This is ADR-010's plan document applied to every screen: the shape is Inkuna's own, versioned, and not promised field by field.

**4. Keep the lent service.** Nothing to design, but `pkg/inkuna` stays coupled to `internal/app` for good, which ADR-014 decided against.

## Decision

**What the desktop reads and edits through the lent service becomes `*pkg/engine.Local` methods that return and take versioned view documents. The desktop passes a document's body to the view unchanged, and `desktop.Lend` and `internal/engine.WithPlanView` go.**

### The document

```go
// Document is a screen's read, or an editor's content, as JSON.
type Document struct {
	SchemaVersion int             `json:"schemaVersion"`
	Kind          DocumentKind    `json:"kind"`    // what the body is, such as "run" or "configuration"
	Version       int             `json:"version"` // the body's shape, per kind
	Body          json.RawMessage `json:"body"`
}
```

- **The body is the view's JSON.** It is what the service's view wrote, key for key, so `frontend/src/types.ts` reads it unchanged.
- **Its fields are not promised one by one.** A caller outside the desktop reads a body as Inkuna's own JSON, as it reads a plan's document.
- **`Version` says when a reader must change.** It goes up, per kind, when a field is removed, renamed, or changes meaning, and stays when a field is added. A reader that does not know a version shows what it can, or refuses.
- **No body carries a secret's value.** The configuration's body carries each secret's status, as the settings form does today.

### The methods

- **One method per read**, named for what it reads, with typed arguments and a `Document` result: `RunView(ctx, run)`, `Configuration(ctx)`, `Rules(ctx, project)`, and so on. A method that edits takes the body of the kind it edits, as the view sends it, and returns the document it reads next. Each runs under the caller's context bound to the engine's lifetime, as #133–#140's do.
- **A small result stays typed.** A string, such as `CommentTarget`'s stage or `RulesToYAML`'s YAML, or a list of a few fields is a Go type, as #133–#140 made them. A document is for a screen's view.
- **`Engine` is unchanged.** Every new method is on `*Local`, since each reads or edits what is on this machine.
- **`pkg/engine` owns each kind.** It builds a body from the engine's own types and reads an edit's body into them. `internal/desktop` imports neither `internal/app` nor `internal/storage` for these, as ADR-014's final boundary requires.

### The plan screen

The plan screen's extras, what planning decided and spent, come from what the engine stores with the plan, read as a `plan` document (`PlanView(ctx, plan)`), rather than from the planning call through a context. What planning knows and does not store yet is stored with the plan by the pull request that adds the plan document.

### The order

1. This record.
2. The run detail, the run list, and the inbox, and the rerun and plan screens. This removes `WithPlanView`.
3. Settings: `inkuna.yaml`, runtimes, usage and cost, and the tracker-shaped writes.
4. The editors: agents, remote agents, the catalog, rules and the stage library, the docs graph, and the Dashboard. This removes `desktop.Lend`.

### Left open

| Question | Settled by |
| --- | --- |
| Which planning results the plan document stores that are not stored today, and how | step 2 of #148 (below) |
| Whether a document kind later gets a typed summary beside it, for a caller that needs one | the issue that has such a caller |

### What step 2 settled

- **The run, inbox, plan, and rerun screens are 18 kinds** in `pkg/engine/documents.go`: `run`, `runs`, `runTask`, `stepContext`, `artifacts`, `artifact`, `gateArtifacts`, `rounds`, `failure`, `review`, `resume`, `messages`, `threads`, `thread`, `planScreen`, `rerun`, `rerunOutlook`, and `ruleEdits`, each at version 1. The plan's own document (ADR-010) stays `Plan.Document`; the approval screen around it is `planScreen`.
- **Each kind's shape is recorded** as the key paths its body writes, in `pkg/engine/testdata/documents/<kind>.v<version>.keys`. `TestEveryDocumentKeepsItsVersionsKeys` fails when a body stops writing a recorded key, even under `-update`, so removing or renaming a key raises the version; a key added is recorded with `-update`.
- **Planning keeps what the screen shows with the plan.** Migration 043 adds `workflows.planning_json`: the orchestrator's staffing decision, the events planning emitted, and when a reused decision was first made. The notes, the usage, and the workflow were already stored. The agent candidates and the MCP servers are read as they are when the screen is read, as the rerun screen already did. A plan made before 043 shows no decision or events.
- **A binding returns a body as `any`.** Wails sends `json.RawMessage` as it is, but types it as `jsontext.Value`, which the view has no definition of; as `any`, the view reads it with its own types in `frontend/src/types.ts`, which it already did, and the generated models lose the service's view classes.
- **Errors reach the view through `forView`**, as #133–#140's do: a refusal shows its reason, and a read of something the engine does not have says it was not found.
- Planning still takes the service's request type, and Approve & run still checks the plan with `app.CheckApprovalShown`; both leave with the lent service in step 4.
- `app.RerunOutlook` refuses an edit, or a stored revision, without the run's steps in order, before comparing them step by step: as a public method it takes any JSON.

### What step 3 settled

- **Settings, cost, and the tracker results are 8 more kinds**, each at version 1: `configuration`, `runtimes`, `runUsage`, `taskCost`, `periodCost`, `linearIssue`, `storyDone`, and `trackerChange` (`pkg/engine/settings.go`).
- **An edit takes the bytes the form sends and answers with the document it reads next.** `SaveConfiguration(ctx, file)` takes the configuration document's `file`; `SaveRuntime(ctx, name, runtime)` an entry of the runtimes document; `DeleteRuntime` the name. Each refuses a request that has already ended and, once started, completes. The desktop's secret changes reread the configuration through `ConfigurationView`.
- **Two results stay typed**, as small results: `ValidateConfiguration` returns `[]FieldError{Field, Message}`, and `CommentTarget` the stage's name.
- **The configuration document carries no secret's value.** Its shape holds each secret's declaration and status only, and its environment overrides are a fixed list of variables that carry none (`config.Overrides`); `TestTheConfigurationIsADocumentOnLocal` saves a secret and checks the body does not hold it.

### What step 4 settled

- **The editors are 13 more kinds**, each at version 1, in `pkg/engine/editors.go`: `agents`, `agentDefinition`, `agent`, `remoteAgents`, `remoteAgentPreview`, `catalog`, `catalogResult`, `rules`, `stageLibrary`, `rulesCheck`, `rulesDocument`, `docGraph`, and `dashboard`. `rulesDocument` is what `ExpandRules` and `RulesFromYAML` both return. `RulesToYAML` returns the YAML as a string, and `SaveGlobalDefinition` only an error.
- **The desktop's remote agent changes reread through `RemoteAgentsView`**, as its secret changes reread through `ConfigurationView`.
- **`desktop.Lend` is gone**, with the adapter's lent service. `pkg/inkuna` still binds `internal/app.Service`, which binds no method, until #141 drops it from `Bind`; #141 did.
- **The desktop's last uses of `internal/app` moved.** Planning takes `desktop.WorkflowRequest` and a rerun `desktop.RerunRequest`, each with the JSON keys the view already sends. The check that Approve & run starts only what the screen showed is `plandoc.CheckShown`, a pure comparison of two workflows, which `app.CheckApprovalShown` now wraps as a refusal.
- **The boundary is tested now**, not in #141: `TestTheDesktopImportsNeitherTheServiceNorTheStore` fails when a non-test file in `internal/desktop` imports `internal/app` or `internal/storage`. The desktop's tests may, to read a body as the view type it was written from.

## Consequences

**Easier:**

- The desktop leaves `internal/app` without freezing ~40 internal types as public API. A feature that adds a field to a screen changes no public Go type.
- The view does not change: it reads the same JSON.
- A caller outside the desktop, such as a TUI or a test, can show any screen the desktop shows.

**Harder:**

- A caller outside the desktop parses JSON without Go types, and follows `Version`.
- A shape change must bump its kind's version, which a reviewer has to notice; the tests below catch a removed key.

**What later work must keep true, and where Go enforces it:**

| Rule | Where Go enforces it |
| --- | --- |
| Every document kind has a version and a sample body | a kinds test in `pkg/engine` |
| A body writes every key the service's view wrote | a JSON-key test per kind in `pkg/engine` |
| `pkg/engine` names no `internal/` type | `pkg/inkuna/publicapi_test.go` |
| `internal/desktop` imports neither `internal/app` nor `internal/storage` | `TestTheDesktopImportsNeitherTheServiceNorTheStore` in `internal/desktop`, added by step 4 rather than #141 |
| No body carries a secret's value | `TestSetupSavesConfigurationAndSecretsWithoutLeakingValues` and the configuration document's test |

**Worth revisiting** if a caller outside the desktop needs to act on a document's fields in Go, which would justify a typed summary for that kind.
