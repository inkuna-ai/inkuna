---
title: Extension API
lastUpdated: 2026-12-21
author: Brandon Manning
tags: [extensions, architecture, config, ui, storage, planning]
status: current
---

# Extension API

Another Go module can embed Inkuna and plug extensions into it: sinks that receive what Inkuna records, policies that can refuse what Go allowed, an identity provider, definition sources, a secret store, notifiers, and screens of its own. Everything in Inkuna lives under `internal/`, which Go does not let another module import, so without a public seam there is nothing to plug into. This document describes that seam: a composition root for the desktop app, `pkg/inkuna`, an engine with no window, `pkg/engine`, and a small set of extension points, `pkg/extension`. Inkuna's own binary is built through the same root with no extensions, and a point with nothing registered changes nothing. Every point `extension.Registrar` offers is built, though definition sources apply only their `catalog` mode ([Definition sources](#definition-sources)); [What is not built](#what-is-not-built) lists what is missing, a tracker extension point among it.

## Decisions

| Decision | Choice | Why |
| --- | --- | --- |
| Seam | A narrow `pkg/` API, never an opened `internal/` | `internal/` can keep changing freely. Only `pkg/` is a promise to another module. |
| Public types | `pkg/extension` defines its own types, and `internal/app` converts at each call | Exposing `domain` structs would make every field of every internal type public API. |
| Validation | Go's checks always run, and an extension can only refuse | Go stays the only validator ([architecture.md](architecture.md#trust-boundaries)). |
| Storage | The store moves behind an internal interface, with backends built into Inkuna and SQLite the default. It is not an extension point yet. | An organization may want its engines' state in a database it governs, as the real store. A public point would make the store's types public before the interface has settled. Records leave through sinks meanwhile. See [Storage](#storage). |
| Modes | Every shared definition carries a mode, and a mode a build does not apply fails closed | A mode can be applied in a later build without changing the API, and none is ever applied as something weaker. |

## Embedding Inkuna

```mermaid
flowchart LR
    subgraph Inkuna["github.com/inkuna-ai/inkuna"]
        Internal["internal/*<br/>domain, app, adapters"]
        Ext["pkg/extension<br/>Extension, Registrar,<br/>sinks, Policy, ..."]
        Root["pkg/inkuna<br/>Run(Options)"]
        Engine["pkg/engine<br/>Open(ctx, Options)"]
        Main["main.go<br/>Run with no extensions"]
        Front["frontend/<br/>renderInkuna(root, views)"]
        Internal -- "imports" --> Ext
        Root -- "internal/engine.New, then Start in OnStartup" --> Internal
        Engine -- "internal/engine.Open" --> Internal
        Main --> Root
    end
    subgraph Embed["An embedding module"]
        Impl["its extensions"]
        EMain["main.go<br/>Run with extensions and assets"]
        EFront["frontend/<br/>renderInkuna(root, itsViews)"]
        Impl --> EMain
    end
    Impl -. "implements" .-> Ext
    EMain -- "inkuna.Run(Options)" --> Root
    EFront -. "imports" .-> Front
```

- **Versions.** An embedding module pins a tagged Inkuna release.
- **Where a seam starts.** A feature that needs a new extension point adds it here, with a no-op default and tests, before anything implements it.

## `pkg/inkuna`: the composition root

`pkg/inkuna.Run` builds the engine with `internal/engine.New`, which calls `app.New`, and calls `wails.Run` with the assets and `*app.Service` bound. It gives the engine the window's dialogs and change events, and starts it once Wails has turned away a second launch ([lifecycle.md](lifecycle.md#startup)). `app.New` (`internal/app/service.go`) creates every dependency itself: the secret store (the keychain unless an extension registers one), runtimes from `inkuna.yaml`, the notifier, the store, and the A2A bus.

```go
package inkuna

// Options is what a binary that embeds Inkuna passes to Run.
type Options struct {
	Assets  fs.FS  // the built frontend; required
	Icon    []byte // the macOS Dock image outside an app bundle; nil leaves the default
	Bind    []any  // extra Go objects the frontend may call
	DataDir string // "" discovers it as Inkuna always has

	Product    extension.Product     // the window title and the name in Settings; zero is Inkuna's own
	Extensions []extension.Extension // registered in order before startup
}

// Run starts the desktop app and returns when it quits.
func Run(options Options) error
```

Inkuna's own `main.go` checks that its frontend was built, then calls `inkuna.Run(inkuna.Options{Assets: assets, Icon: appIcon})`. `Run` passes the product and the extensions to the engine, which registers the extensions before it reads any configuration. With the zero product and no extensions it is Inkuna's own app. `inkunactl doctor` builds its engine that way.

- **Assets.** `go:embed` reaches only files under the embedding package, and the built `ui/dist` sits beside the root package, so `pkg/inkuna` cannot embed it. Every binary passes the bundle it was built with, and `Run` refuses to start without one. Inkuna's `main.go` passes its own. An embedding binary builds its own bundle (see [The view](#the-view)) and passes that.
- **Icon.** The Dock icon outside a bundle is set by cgo code in `pkg/inkuna` (`setDockIcon`), from the bytes the binary passes. Inkuna's `main.go` embeds `build/appicon.png` on macOS only. `pkg/inkuna` also links the `UniformTypeIdentifiers` framework on macOS, which Wails uses without linking, so every binary built through `Run` links it.
- **Bind.** Wails generates TypeScript for every bound object, so an extension's screen calls its own Go service, bound beside `*app.Service`, rather than a method added to Inkuna's.
- **inkunactl.** It uses internal packages directly and builds an engine only for `doctor`. An embedding binary whose CLI applies its policies needs a `pkg/inkuna` entry for the CLI too. See [Open questions](#open-questions).

## `pkg/engine`: an engine with no window

`pkg/engine` opens the same engine in a process with no window, and imports nothing from Wails, directly or through `internal/`. It defines the `Engine` interface, with its requests, results, and errors ([ADR-010](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/010-engine-public-types.md), [engine-api.md](engine-api.md)). `*Local` only opens and closes an engine so far, and implements `Engine` next.

```go
package engine

// Options is pkg/inkuna.Options without the view.
type Options struct {
	DataDir    string                // "" discovers it as the desktop does
	Product    extension.Product     // zero is Inkuna's own
	Extensions []extension.Extension // registered in order before anything on disk is read
}

// ErrDataDirInUse is what Open returns, wrapped, while another engine or
// Inkuna app holds the data directory.
var ErrDataDirInUse error

// Open starts an engine on a data directory, or returns an error and no engine.
func Open(ctx context.Context, options Options) (*Local, error)

// Close shuts the engine down. Calling it again does nothing.
func (local *Local) Close(ctx context.Context) error
```

`Open` does everything the desktop's startup does ([lifecycle.md](lifecycle.md#startup)) and returns its error. `Close` returns once every run and process the engine started has ended and it has given up the data directory.

## `pkg/extension`: extension points

An extension is a value with a name that registers what it provides:

```go
package extension

// Extension is one unit an embedding binary plugs into Inkuna.
type Extension interface {
	Name() string // lower-case, unique in the build, used in errors and in inkuna.yaml
	Register(Registrar) error
}

// Registrar is implemented by Inkuna and is valid only during Register.
// Inkuna gains a method here whenever an extension point is added.
type Registrar interface {
	Capability(Capability)
	Identity(IdentityProvider)
	AuditSink(AuditSink)
	UsageSink(UsageSink)
	Policy(Policy)
	DefinitionSource(DefinitionSource)
	SecretStore(SecretStore)
	Notifier(Notifier)
}
```

The registrar is the part Inkuna implements, so Inkuna can add methods to it without breaking an extension. Each point's own interface is the part an extension implements, so it stays small and never gains a method. New behaviour arrives as a new interface. One extension may register several points, so they can share one client and one sign-in. An extension that holds resources (such as a network listener or a buffered exporter) implements the optional `extension.Closer` interface; Inkuna calls `Close(ctx)` once at shutdown, in reverse registration order, after every run and sink delivery loop has stopped.

`Run` refuses to start when the product has a version but no name, and, naming the extension, when:

- an extension is nil, or its name is not a lower-case letter followed by lower-case letters, digits, or hyphens, or is `inkuna`, which namespaces Inkuna's own;
- two extensions share a name;
- `Register` returns an error;
- Inkuna refuses something it registered, such as a capability outside its namespace;
- a registrar is used after its `Register` returned, while later extensions are still registering. Once the app has started nothing reads a registrar again, so a call then panics rather than being dropped;
- an identity provider or a secret store is nil, or more than one of either is registered, by one extension or by several;
- an audit, usage, or event sink, a policy, a definition source, or a notifier is nil.

Registration is all or nothing: the first refusal stops startup, so an app never starts with part of an extension in place.

### Where each point attaches

```mermaid
flowchart TB
    subgraph App["internal/app"]
        Events["appendRunEvent<br/>(every run event)"]
        Bus["a2a.Bus observers<br/>(every task snapshot)"]
        Guard["tracker.Guard.write<br/>(every tracker write)"]
        Approve["startApproved, ApproveReview,<br/>RequestChanges"]
        Grant["executeAgentStep, serveAgentTask<br/>(MCP grants, allowed permissions)"]
        Saves["SaveRules, SaveAgent,<br/>SaveConfiguration"]
        Caps["Capabilities() binding"]
        Usage["recordUsage, recordPlanningCall<br/>(every model call)"]
        Loaders["agent.Build, rules.LoadLibrary,<br/>skill discovery, catalog"]
        Resolver["secrets.Resolver<br/>(after the environment)"]
        Notify["notify.Multi<br/>(beside the desktop)"]
    end
    Audit["AuditSink.Record"]
    UsageSink["UsageSink.Record"]
    EventSink["EventSink.Record"]
    Policy["Policy.Check"]
    Capability["Capability"]
    Identity["IdentityProvider.Current"]
    Source["DefinitionSource.Snapshot"]
    Secrets["SecretStore.Get, Set, Delete"]
    Notifier["Notifier.Notify"]
    Resolver --> Secrets
    Notify -- "queued, in order" --> Notifier
    Usage --> UsageSink
    Identity -- "principal" --> Approve
    Identity -- "principal" --> Usage
    Source -- "checked like local files" --> Loaders
    Events --> Audit
    Events -- "every kind" --> EventSink
    Bus --> Audit
    Guard --> Audit
    Approve --> Audit
    Guard -- "after Go's checks pass" --> Policy
    Approve -- "after Go's checks pass" --> Policy
    Grant -- "after Go's checks pass" --> Policy
    Saves -- "after Go's checks pass" --> Policy
    Capability --> Caps
```

### Capabilities

```go
// Capability is a feature this build has, reported to the view.
type Capability struct {
	ID    string // namespaced by extension, e.g. "example.audit"
	Label string // required
}

// Product is what the view names the app; the zero Product is Inkuna's own.
type Product struct {
	Name    string // required whenever Version is set
	Version string
}
```

A capability's ID is its extension's name, a dot, then lower-case letters and digits, separated by single dots or hyphens, and is unique in the build. The `Capabilities()` binding (`internal/app/extensions.go`) returns the product and every extension's capabilities in registration order, each with the extension that registered it. The product carries `inkuna` when it is Inkuna's own, and Settings names an embedding product and what its extensions add beside Inkuna's build. Inkuna registers no capabilities of its own, so with no extensions the list is empty: Inkuna's own views stay unconditional, and a capability gates only what an extension adds ([The view](#the-view)).

### Audit sink

```go
type AuditEvent struct {
	ID           string    // "<installation>/audit/<n>", unique, stable across redelivery
	Time         time.Time
	Kind         string    // "run.event", "a2a.task", "tracker.write", "approval", "config.save", ...
	Installation string
	Project      string
	Task, Run    string
	Actor        string    // "user", an agent's name, or "inkuna"
	Principal    string    // the person on whose behalf, by Principal.ID; see Identity
	Summary      string
	Fields       map[string]string
}

type AuditSink interface {
	Record(context.Context, AuditEvent) error
}

// Permanent marks a refusal that offering the record again cannot fix: the
// record becomes a dead letter at once. A usage sink returns it too.
func Permanent(err error) error
func IsPermanent(err error) bool
```

The records, decisions, and definitions in `pkg/extension` carry JSON tags, so a sink that forwards them as JSON sends the same names everywhere. Every source of audit events has one choke point:

| Kind | Choke point | What it carries |
| --- | --- | --- |
| `run.event` | `Store.AppendEvent`, which `Service.appendRunEvent` (`internal/app/workflow.go`) calls for every run event | The event's kind, step, step run, sequence, and any artifact's digest, and the run's task, project, and approver, queued in the event's own transaction. Never the event's summary: summaries are written for the run's timeline, and every kind can hold what a worker, a command, or a person wrote, redacted of secrets but not of content. A tool event names a command or starts its output, a file change carries the tool's input, a warning a line of stderr, an error a failed check's log or the worker's failure, a completion the worker's handoff, and a lifecycle event can quote a step's prompt. A `message` event is what an agent said, part of its transcript, and a `usage` event belongs to the usage sinks, so neither is audited. The actor is the step's agent for tool calls, file changes, and completion, and `inkuna` otherwise. |
| `tracker.write` | The run event `recordTrackerWrite` appends for a `tracker.Guard` write | Recorded with its own kind instead of `run.event`, by its structured fields: the tracker, action, kind or update, issue, outcome, and URL. Its description and reason stay out, since they can quote the comment or title it wrote. |
| `a2a.task` | A second observer on the bus (`a2a.WithObserver`, which takes several, so `notifyThread` keeps its own) | A task when it is sent and each time its state changes, once per state: an artifact added to a task that has ended records nothing more. Its agent, state, and how many messages and artifacts it holds, never what they say. |
| `approval` | `approvePlan`, `startApproved`, `WithdrawApproval`, `resumeRun`, `ApproveReview`, `requestChanges`, `AnswerInput` | `Fields["decision"]` is `plan.approve`, `run.start`, `approval.withdraw`, `run.resume`, `run.rerun`, `review.approve`, `review.changes`, or `input.answer`, with the principal who decided. A plan's approval names the approval and its digest, and comes before any run; the start names the run, the approval, and its approver. The summary is Inkuna's wording alone, without the run's title, and the run, task, and project are named by ID. An answer names the option chosen when it was one offered, never written text. |
| `config.save`, `rules.save`, `library.save`, `agent.save`, `agent.delete` | `saveConfigurationLocked`, `SaveRules`, `SaveGlobalDefinition`, `SaveAgent`, `DeleteAgent` | The file's path and the `sha256:` digest of the bytes the save wrote, never its content. The digest is of what was written, not of the file read back, which another save could have replaced by then. |
| `history.delete` | `DeleteTasks`, `DeleteRun` | The task and the runs removed. |

Saves and deletions do not otherwise ask who is acting, so their events name a principal when the identity provider answers and leave it empty when it does not, rather than undoing the change.

Every sink, audit, usage, or event, is delivered to the same way ([Delivery](#delivery)). `outbox.sinks.<name>.kinds` in `inkuna.yaml` narrows an audit sink to the kinds it lists (`extension.AuditKinds()` lists every one), so an operator who must keep, say, run events on the machine can: the other kinds are passed over and count as taken. It narrows an [event sink](#event-sink) the same way, by run event kinds. It can never widen what a sink receives, and a sink narrowed by a kind of the other sort, an audit sink by `stage.usage` or an event sink by `approval`, stops the app from starting.

**Invariant.** An audit event carries only what Inkuna has already persisted, in the redacted form it persisted it. It never carries a secret value, a worker transcript, or file content.

### Policy

```go
// Decision is something Go has already decided to allow.
type Decision struct {
	Point     string            `json:"point"`             // PointPlanApprove ("plan.approve"), ... one per row below
	Project   string            `json:"project,omitempty"` // the project's ID; empty for inkuna.yaml and global agents
	Actor     string            `json:"actor"`             // "user", the step's agent for mcp.grant, "inkuna" for its own tracker updates
	Principal Principal         `json:"principal"`         // with their groups, for role-based policies
	Details   map[string]string `json:"details,omitempty"` // the point's facts, below
}

type Verdict struct {
	Refuse bool   `json:"refuse"`
	Reason string `json:"reason,omitempty"` // shown to the person, as Go's reasons are
}

type Policy interface {
	Check(context.Context, Decision) (Verdict, error)
}
```

A policy runs only after all of Go's own checks have passed, so it can refuse what Go would allow but never allow what Go refused. A verdict can only refuse. Narrowing, such as dropping one MCP server from a grant rather than refusing the step, is not built: it would need a policy to return a changed decision, and Go would have to prove it a subset of the one it allowed.

`Service.decide` (`internal/app/policy.go`) asks the policies in registration order and stops at the first refusal. Each is given its own copy of the decision, so one cannot change what the next is asked. A detail with no value is left out, a list is sorted and comma-separated, and commands are one per line, since a command can hold a comma. A saved file is named by its path and the `sha256:` digest of the bytes the save would write, never by its content.

| Point | Where it is checked | Details | On refusal |
| --- | --- | --- | --- |
| `plan.approve` | `approvePlan`, after `reviseFrom`'s checks and `checkApprovalCurrent`, before the approval is recorded | `workflow`, `task`, `rule`, `rerunOf`, `steps`, and the agent steps' `agents`, `runtimes`, `models`, `permissions`, `mcpServers`, `userMcpServers`, `trackerKinds` | The plan is not approved; it shows the reason. |
| `run.start` | `startApproved`, after the approval's checks: still pending, a starter it allows, the plan it was revised from and the policy digest unchanged, and the checkout check; before a proposed `branching.yaml` is written | `approval`, `workflow`, `task`, `rerunOf`, `approver`, `starter` | The run does not start, and the approval stays pending. |
| `review.approve` | `ApproveReview`, after `resumable`, before the run moves | `run`, `task`, `workflow`, `round`, `gates`, `approvedBy` | The gate stays paused. |
| `tracker.write` | `tracker.Guard.write`, after `allow`'s checks, through `Guard.SetPolicy` | `tracker`, `action`, `kind` or `update`, `issue`; never what the write says | The write is refused like one `tracker.yaml` forbids, and recorded so. |
| `mcp.grant` | `executeAgentStep`, once `mcpGrant` resolved the step's servers, for a step granted any server or given any of the user's own | `run`, `task`, `step`, `agent`, `runtime`, `permission`, `servers`, `userServers`; never a secret | The step fails before its CLI starts. |
| `permission.grant` | `serveAgentTask`, when a person allows a worker's permission request | `run`, `task`, `step`, `agent`, `runtime`, `permission`, `commands`, `tools` | The request stays denied: the step finishes with the denied turn's handoff, and the run says why. |
| `rules.save` | `SaveRules`, after `editedRules` | `path`, `digest` | Nothing is written. |
| `agent.save` | `SaveAgent`, after its validation and name checks | `agent`, `scope`, `renamedFrom`, `runtime`, `permission`, `secrets`, `mcpServers`, `path`, `digest` | Nothing is written. |
| `config.save` | `saveConfigurationLocked`, after its validation, for every write of `inkuna.yaml`, Settings' and connecting or removing a project's alike | `path`, `digest`, `repositories`, `mcpServers`, `secrets` | Nothing is written, and the running configuration is unchanged. |

- **Who.** The principal is asked for at each check, from the identity provider or the OS user, unless the decision already asked: approving a plan or a review reuses the principal the approval records, and `permission.grant` the one `AnswerInput` asked for when the person allowed it, kept by the request's input ID until the worker asks, and forgotten when the run's assignments are released; a decline keeps nothing; an allowed request Inkuna has no such record of refuses. Inside a run, at `mcp.grant` and `tracker.write`, it is the person at this machine when the check is made, beside the run's approver where a detail names one. A provider that cannot name anyone refuses the decision before any policy is asked.
- **Only what Go would do.** A decision describes what Go is about to do, after every refusal of Go's own: a second start of a workflow with a run going or another approval under way (`reserveStart` holds the workflow from the check to the run's registration), an empty tracker edit or an untitled issue, and a user's server its runtime no longer offers never reach a policy, so a policy's reason never hides Go's. A decision whose project Inkuna could not look up is refused rather than asked without one.
- **Failing closed.** A policy that returns an error, panics, ends its goroutine without returning (`runtime.Goexit`), or does not answer within ten seconds (`policyTimeout`) refuses. A policy runs apart, so one that ignores its context cannot hold a decision past the deadline, and the message of an error it returns is read there too, so one whose message blocks or panics refuses as well. A check given up on keeps running until the policy returns, so a policy may have eight running at once (`policyInFlight`), abandoned ones included; past that a decision is refused at once, saying the policy is still deciding earlier requests. A panic's value goes to the log, not to the person.
- **Reasons.** A policy is named as a sink is, by its extension and its place among that extension's policies: `example/policy`, then `example/policy-2`. A refusal reads `policy "example/policy": Only release managers approve plans`, one without a reason `policy "example/policy" refuses this`, an error `policy "example/policy" could not decide, so this is refused: …`, and a timeout `policy "example/policy" did not decide within 10s, so this is refused; try again`.
- **Locks.** `config.save` and `run.start` hold `configMu` while the policies answer, so the configuration cannot change between Go's checks and the write or the run's start; a slow policy holds up other saves for at most its deadline. `plan.approve` does not: a start checks the plan, and the policy digest, again ([ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md)). `agent.save` holds `agentFilesMu` from the check that the name is free to the write, as an agent deletion does, so two saves cannot both find a name free. `permission.grant` asks without the step's lock.
- **The deadline wins.** An answer that arrives as the deadline passes refuses: `askPolicy` checks the deadline after it has an answer, since either may be taken first when both are ready.
- **No policy, no change.** With no policy registered, `decide` returns at once and asks no one who is acting, so a build without policies decides as Go alone does.

```mermaid
sequenceDiagram
    participant V as View
    participant S as Service
    participant G as Go checks
    participant P as Policies
    V->>S: StartWorkflow(plan): approve, then start
    S->>G: reviseFrom, ValidateWorkflow
    alt Go refuses
        G-->>V: reason
    else Go allows
        S->>P: Check(plan.approve)
        alt any policy refuses, errs, or times out
            P-->>V: reason, naming the policy
        else all allow
            S->>S: approval recorded
            S->>G: approval pending, starter, plan and policy digests unchanged
            alt Go refuses
                G-->>V: reason
            else Go allows
                S->>P: Check(run.start)
                alt any policy refuses, errs, or times out
                    P-->>V: reason, and the approval stays pending
                else all allow
                    S->>S: approval spent, run starts
                    S-->>V: run
                end
            end
        end
    end
```

### Usage sink

Every model call is already one `usage` row ([architecture.md](architecture.md#usage-accounting)), written by `Service.recordUsage` and `Service.recordPlanningCall` (`internal/app/usage.go`) through `storage.Store.RecordUsage`. A usage sink receives the same call as a typed record, so costs can be summed and audited without parsing an audit event's string fields:

```go
// UsageRecord is one model call and what it cost, as Inkuna stored it.
type UsageRecord struct {
	ID           string  // "<installation>/<usage row id>", unique across machines, stable across redelivery
	Installation string  // random, made once per data directory
	Principal    string  // Principal.ID of who started the work: the run's approver, or the task's creator for planning calls
	Project      string
	Task, Run    string
	Step         string
	Attempt      string  // the step run that made the call, as event.Event.Attempt names it; empty for a planning call
	Call         string
	Turn         int
	Kind         string  // "worker", "peer", "orchestrator"
	Agent        string
	Runtime      string
	Model        string  // the model Inkuna asked for
	ModelUsed    string  // the model the stream named
	AuthMode     string  // "api-key", "subscription", or ""
	Outcome      string  // "completed", "failed", "timed-out", "cancelled", "interrupted"
	StartedAt    time.Time
	FinishedAt   time.Time
	Tokens       Tokens  // input, cache write, one-hour cache write, cache read, output, and reasoning, part of output
	Premium      float64 // Copilot premium requests
	PremiumMilli int64   // the same, in thousandths
	Cost         Cost    // Source ("reported", "estimated", "unknown"), Micros and Cents, EstimatedMicros and EstimatedCents, PricingVersion
	Confidence   string  // "exact", "derived", "partial", "none", or "legacy"
	Sources      []int64 // the run events the figures were read from, by their sequence in the run's event log
	Baseline     string  // the record whose session totals a derived call was reduced by
}

type UsageSink interface {
	Record(context.Context, UsageRecord) error
}
```

- **Sums stay honest.** A record carries the cost's source and pricing version as the row has them, so a sink can keep reported and estimated sums apart and count unknown calls, as `domain.TotalCost` does, and can reprice estimates when a pricing version is found wrong.
- **One transaction.** `RecordUsage` writes the outbox row in the same transaction as the usage row whenever a usage sink is registered. A planning call is stored before its task is, so `recordPlanningCall` names the project and the person planning (`Store.RecordUsageFor`); any other call's are read from its run. Deleting history deletes a task's usage rows (`internal/storage/delete.go`), so a sink fed by reading the `usage` table later would lose every call of a task deleted before delivery. Deletion never touches the outbox.
- **Backfill.** The first time a data directory starts with a usage sink registered, every existing usage row is queued once, oldest first, and the outbox records that it did (`outbox_backfills`). A usage row is queued at most once, so a call recorded while the backfill runs is not queued twice. Calls recorded later by a build without a usage sink are not queued.
- **Never a prompt.** A record carries counts and figures only: no prompt, prompt section text, transcript, or file content. Section byte sizes stay local.
- **Exact sums.** Costs are whole millionths of a US dollar (`cost.micros`, `cost.estimatedMicros`) and premium requests whole thousandths (`premiumMilli`), so a sink's totals add up exactly; the fractions beside them are the same figures for readers from before ([ADR-018](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/018-normalized-usage.md)). `confidence` says how the figures were obtained, so a sink can tell a total that is a floor (`partial`, `none`, `legacy`) from one that is not. `sources` can be followed on the machine that made the call (`inkunactl run events`); the record never carries the events themselves. Each call is stored once, under the key it started with, so a call stored again, as a recovery might, is never queued again; a call a crash stopped is stored at the next start, `partial` and `interrupted`, and queued then. With `sources`, the record holds a slice, so Go cannot compare two records with `==`.

**Without a sink.** `inkunactl usage export [--since DATE] [--format csv|jsonl]` writes the same records from the local `usage` table, so anyone can audit their own costs: `Store.UsageSince` reads each row with the origin `queueUsage` would give it, and `UsageRecordOf` builds the record a sink receives, with the same ID. `jsonl` writes one `UsageRecord` per line as a sink's JSON; `csv` flattens it, with a reported cost and an estimated one in separate columns and an unknown cost left blank rather than zero ([architecture.md](architecture.md#cost-per-task)). `--since` keeps calls that ended at or after a local date or an RFC 3339 time. Unlike a sink, it sees only what history deletion left.

### Event sink

```go
// EventSink receives every run event Inkuna records, as the envelope
// pkg/event defines and `inkunactl run events` prints. Record must be
// idempotent on the event's Installation, Run, and Sequence.
type EventSink interface {
	Record(context.Context, event.Event) error
}
```

`Registrar.EventSink` registers one, named as the other sinks are: `example/events`, then `example/events-2`. It receives the run event envelope ([architecture.md](architecture.md#run-event-log)), typed, where an audit sink's `run.event` carries a few facts as strings ([ADR-019](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/019-sink-delivery.md)):

- **What the log wrote.** Every event the run event log writes, from a runtime's stream, an attempt's end, or a run's own state, is queued as the outbox's `event` kind in the transaction that writes it, read back as `RunEvents` reads it (`Store.appendFacts`). A sink receives what `inkunactl run events` returns for the same event, with the installation filled in at delivery, never a field the log does not keep.
- **Every kind.** `stage.message` and `stage.usage` included: the envelope holds no text from a run, so none is left out for content. A check's `stage.result` or `stage.error` carries its place, duration, and exit code (`event.Check`), never its command ([architecture.md](architecture.md#run-event-log)). `outbox.sinks.<name>.kinds` narrows a sink to some (`event.Kinds()` lists every one).
- **Named by installation, run, and sequence.** Those three name an event uniquely across machines, so a sink drops one it already has. Where one string must name it, as in `inkunactl sinks dead`, it is `<installation>/<run>/<sequence>` (`app.EventID`).
- **No backfill.** A sink gets the events recorded from its first start on, and whatever its kind still has in the outbox. The migration that built the log queues nothing. A run's earlier events are read through `pkg/engine.RunEvents`.
- **The audit `run.event` stays.** It is still queued for audit sinks, so a build with both kinds of sink is given a run event once by each, under two IDs each sink keeps apart.
- **Schema versions** follow `pkg/event.SchemaVersion`. A sink receives the newest version the build writes.

### Delivery

With an audit, usage, or event sink registered, Inkuna stores each record in an outbox table before handing it on (`internal/storage/outbox.go`). A delivery loop per sink (`internal/app/outbox.go`) then gives it the records of its kind in order, so a slow or failing sink never blocks a run and a crash never loses a record. [ADR-019](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/019-sink-delivery.md) records these guarantees:

- **Names.** A sink is named by its extension, its kind, and its place among that extension's sinks of the kind: `example/audit`, then `example/audit-2`, and `example/usage` and `example/events` alike. The outbox keeps how far each name has got, so a restart carries on where it stopped. A sink added to a data directory later is given every record of its kind still in the outbox.
- **Retries.** One `Record` call may take a minute. A record the sink refuses, panics on, or does not answer in time is offered again after a wait that doubles from a second to five minutes, and nothing after it is offered meanwhile. A call that ignores its context runs apart, so it cannot stop the loop, and a sink has one call running at most: a retry after a timeout waits for the call still running, which is for the same record, rather than starting another, and the next record waits for it too.
- **At least once.** How far a sink got is saved after each batch, before each wait, and, when a save failed, again once the sink has nothing left to do, so a record accepted just before a crash may be offered again. A sink must be idempotent on the record's ID, which is the same at every offer, a dead letter's included (`app.RecordID`), and an event sink on the event's installation, run, and sequence.
- **Dead letters.** A record a sink cannot take is set aside, and the sink is given the next one: at once when `Record` returns an error wrapped in `extension.Permanent`, and otherwise once the sink has refused it for `outbox.deadLetterAfter` (24 hours) from its first refusal of that record in a row, a timeout or a panic counting as a refusal. The count is the record's own: a dead letter offered again starts a new one, and a record refused before it keeps its day unless the dead letter was refused meanwhile, when it starts again, so nothing is set aside sooner than the bound. Only the record's own outcome, or the sink moving past it in order, ends its count. A dead letter keeps the record in the outbox, with its reason (`permanent`, `refused`, or `backlog`), the sink's last error, and its refusals (`outbox_dead_letters`). `inkunactl sinks redeliver NAME (--all | ID...)` queues dead letters, by the IDs `inkunactl sinks dead NAME` lists, to be offered again, ahead of records not yet offered, at the next start with the sink; one refused again is set aside again by the same rules. Only a kind the sink receives is queued or offered: one of a kind it was narrowed away from since goes back to waiting, so age and the cap discard it like the rest. An ID named twice is queued once. It takes the data directory lock, so it refuses while the app runs.
- **Bounds.** A sink holds at most `outbox.maxBacklog` undelivered records (100,000). Past it, the oldest become dead letters with the reason `backlog`, and the sink is moved past them. It keeps at most `outbox.maxDeadLetters` dead letters (100,000), each for at most `outbox.keepDeadLetters` (90 days); past either, the oldest are discarded and counted. One queued to be offered again is kept, and not counted toward the cap, until it is. A loop apart from the delivery loops applies the caps at start and every minute, so a hung sink cannot keep them from being applied. A record every sink that would receive it has taken or set aside, and that no dead letter names, is pruned (a sink narrowed away from its kind never holds it back, even one stuck or dropped from the build) `outbox.keepDelivered` (30 days) after it was queued, hourly, in transactions of a thousand rows. Queueing stays one insert in the writer's transaction.
- **A sink the build dropped.** It keeps its place and is held to the same bounds, so what it has not been given stays, within the cap, until a build with it starts again. `inkunactl sinks forget NAME` removes it and its dead letters; it refuses a sink the last start registered, and a build without sinks registers none. A build with no sinks of its own still applies the bounds in a data directory that has a sink or a queued record, so records left after the last sink is forgotten are still pruned.
- **Doctor.** Doctor shows a row per sink the data directory has had, `Sink example/audit`: how many records wait, and, while it is stuck, how many times in a row it refused and what it last returned. It adds how many dead letters the sink has, the newest one's time, reason, and error, and how many were discarded, without changing the row's status: the sink moved on. A sink the data directory has but this build does not register shows as missing, with its backlog and any refusal it last recorded. `inkunactl sinks` lists the same, with `--json` for ADR-017's envelope; a sink's errors are redacted of declared secrets.

With no sink registered, and none ever in the data directory, nothing is written to the outbox and no loop runs.

### Identity

```go
// Principal is the person Inkuna is acting for.
type Principal struct {
	ID     string   // stable, from the identity provider; the OS user name by default
	Name   string
	Email  string
	Groups []string // as the identity provider names them, e.g. "platform-team"; none by default
}

type IdentityProvider interface {
	Current(context.Context) (Principal, error)
}
```

- **The default.** With no provider registered, the principal is the OS user (`os/user.Current`): its user name as the ID, with no groups. A build without a provider never refuses a decision for want of a name: when the OS cannot name its user, the ID is empty, as on rows from before principals were recorded.
- **Where it is read.** `Service.principal` (`internal/app/identity.go`) asks before every decision that needs a person changes anything: planning a task (`PlanWorkflow`), approving a plan or starting a run over (`startApproved`), resuming a run (`resumeRun`), approving a review (`ApproveReview`), sending changes or replying to a review (`requestChanges`), and answering input (`AnswerInput`). Policies ask at every policy point ([Policy](#policy)). The ID is stored on the task, who created it (`tasks.created_by`, through `Store.CreateTask`), and on the run, who approved it (`executions.approved_by`), so a usage record names who started the work even when it is delivered days later. Both are written with the row and never change: renaming a plan keeps its creator, and a resume or a new round keeps the run's approver. Migration 034 adds the two columns, empty for existing rows.
- **Failure.** When the provider returns an error, names no one (an empty ID), or does not answer within 30 seconds, the decision is refused before anything changes, with the provider's reason and its extension's name, such as `identity provider "example": Sign in to continue`. Runs already started go on, under the principal they recorded.
- **Not for models.** A principal goes to records and policies only. It is stored apart from the task's spec, which prompts are built from, and never enters a worker's or the orchestrator's prompt.

Role-based approvals need nothing more: a policy reads `Decision.Principal.Groups` and refuses, for example, a `tracker.write` approved by someone outside `release-managers`.

### Definition sources

Without a source, agents, skills, stages, groups, and rules come from three places: built-in, the global directories, and the repository's `.inkuna/` ([rules.md](rules.md#where-definitions-come-from), [agents.md](agents.md)). The catalog offers more to copy in ([inkuna-directory.md](inkuna-directory.md#the-catalog)). A definition source adds definitions from outside the machine, already filtered by the source to those the principal may use in the project:

```go
type DefinitionKind string // "agent", "skill", "stage", "group", "rule"

// DefinitionMode says how Inkuna uses a definition.
type DefinitionMode string

const (
	ModeCatalog  DefinitionMode = "catalog"  // offered to copy in, used only once added
	ModeShared   DefinitionMode = "shared"   // used live, below the repository, which can override it
	ModeEnforced DefinitionMode = "enforced" // used live, above the repository, which cannot override it
)

type Definition struct {
	Kind    DefinitionKind
	Name    string
	Mode    DefinitionMode
	Scope   string            // who it is shared with, as the source names it ("team:platform"); shown and recorded
	Version string            // changes whenever the content does
	Files   map[string][]byte // by slash-separated path, in the formats Inkuna reads: "<name>.md", an agent
	                          // file; a skill's "SKILL.md" and the files beside it; "<name>.yaml", a library
	                          // file defining only Name or a rules file holding only that rule
}

type Snapshot struct {
	Version     string
	Definitions []Definition
}

// Project identifies a repository to a source.
type Project struct {
	Name   string
	Remote string // origin's URL, so a source can share by repository
}

type DefinitionSource interface {
	Snapshot(context.Context, Principal, Project) (Snapshot, error)
}
```

Each mode places a definition differently. Only `catalog` is applied; the `shared` and `enforced` rows and the live layers in the diagram are where a build that applies those modes would place a definition, and the last column says what this build does instead.

```mermaid
flowchart LR
    subgraph Live["Used live, lowest to highest"]
        direction LR
        B["built-in"] --> G["global"] --> S["shared<br/>(source)"] --> R["repository"] --> E["enforced<br/>(source)"]
    end
    C["catalog<br/>(source)"] -- "inkunactl catalog add<br/>copies into .inkuna/" --> R
```

| Mode | Agents, stages, groups | Skills | Rules | This build |
| --- | --- | --- | --- | --- |
| `catalog` | Listed beside the built-in catalog, named by source and scope; `catalog add` copies them in, as it copies built-in items | Copied into `.inkuna/skills/` | Copied first under `rules:`, as built-in rules are | Applied |
| `shared` | A layer between global and repository: read by `agent.Build` and `rules.LoadLibrary`, and the repository wins by name | Join the repository's skills, which win by name | Matched after the repository's rules, before `default` | Not applied: listed as not applied, and ignored |
| `enforced` | Above the repository: a repository definition of the same name is replaced, and the plan says so | Attached to every agent step in the project, as `conventions` is here | Matched before the repository's rules | Not applied: refuses every plan in the project |

The interface carries all three modes, so a build can apply shared and enforced definitions without changing the API. This build applies `catalog` only, and treats the other modes so that nothing weaker than they promise happens (`sources.Read`, `internal/sources/read.go`):

- A `shared` definition that this build does not apply is listed as not applied, with the reason, and ignored. Ignoring it loosens nothing. A plan notes each one.
- An `enforced` definition that this build does not apply refuses every plan in the project, naming the definition and its scope: `definition source "example/source" enforces rule "release" for team:platform, which this build does not apply, so plans in this project are refused until the source changes it or a build that applies it is used`. Applying it as `shared` or ignoring it would let a repository override what was required of it.
- A mode or kind Go does not know is handled as `enforced`: it refuses.

A source is named as a sink is, by its extension and its place among that extension's sources: `example/source`, then `example/source-2`.

**When Go asks.** `Service.readSources` (`internal/app/sources.go`) asks every source at once, for the principal and the project: its name, and its origin's URL with any user information an `http` or `https` URL holds left out, since that can be a token. It asks before each plan (`PlanWorkflow`, before anything is spent), again at approval (`startApproved`, before `configMu`, so a plan made before a source came to enforce something is refused too), whenever the catalog is listed or added from for a project, and once for every project when the app starts. A source runs apart and has 30 seconds (`sourceTimeout`); one that errs, panics, or does not answer in time is one that cannot be reached, and its reason is shown. A build without sources asks no one, not even who is acting.

**Catalog mode.** A source's `catalog` definitions are checked as items of the built-in catalog are (`catalog.FromSource`): each file in its kind's format and named as its definition, no name shared with another of the source's definitions or taken by a built-in, everything it needs built in or offered by the same source, and the catalog's own requirements, such as a description and a rule's narrowing `when`. Unlike the built-in catalog, one that fails is not fatal: it is reported, with Go's reason, and left out with every definition that needs it. The rest are listed beside the built-in catalog, each naming its source and scope, in Settings' catalog dialogs (`CatalogItems`, whose listing carries each source's report) and by `inkunactl catalog list`, and added as built-in items are, from the source that offers them (`AddCatalogItem(project, name, source, global)`, `inkunactl catalog add NAME --source SOURCE`). An added agent records `catalogSource`, `catalogScope`, and `catalogVersion` beside `catalog:`. A source shares a definition for a project, so one is never added to the global directories. Skills are a catalog kind for every catalog: a skill is copied whole into `.inkuna/skills/<name>/`, through a temporary directory beside it renamed into place, so a plan never finds half of one, and an agent brings the catalog's skills it names. Skills can be added only to a repository.

**Checked like local files.** Every definition is parsed and checked by the same code as a file on disk: an agent as an agent file, a skill by `skill.LoadFS` (the `fs.FS` form of `skill.Load`), a stage or group by `rules.ParseLibrary`, a rule by `rules.Parse`. Only `catalog` definitions reach these checks in this build. Applying shared skills would need the places that discover skills, each of which reads the repository's `.inkuna/skills` itself, to share one service method that adds the source's skills; a shared definition that failed would be reported as a broken library file is and skipped, and an enforced one that failed would refuse plans in the project. A source definition gets no more than a repository definition would: the MCP servers and secrets it names must still be declared in `inkuna.yaml`, and every grant goes through the same checks.

**Offline.** Go keeps the last snapshot each source gave for each repository in `<data dir>/sources/`, one JSON file per source and repository, replaced atomically (`internal/sources/cache.go`). When the source cannot be reached, the kept snapshot is used, and the plan notes how old it is; an `enforced` definition in it keeps refusing plans. With no snapshot kept, the source adds nothing, and the plan says so. A kept snapshot is the last one Go saw for the project, so nothing else records whether one held `enforced` definitions.

**inkunactl.** It registers no extensions, so it cannot ask a source. `inkunactl catalog list`, `show`, and `add` offer what the app kept of the repository's sources, checked as the app checks it, and `inkunactl catalog sources [REPOSITORY]` prints each kept snapshot's report: what this build does with each definition, and why. A name that two sources offer, or a source and the built-in catalog, is chosen with `--source`; without it the built-in catalog's item is taken.

**Recorded.** A plan records each snapshot it was made with (`WorkflowSpec.Sources`): the source, the snapshot's version, when it was given, and whether it was a kept one. A `catalog` definition is copied before any plan uses it, so it is a repository definition by then and no plan uses one as a source's. Expansion records each stage's `from:` scope and file. Applying shared and enforced definitions would add those two scopes, and have a plan record each such definition it used with its mode, scope, version, and digest (`rules.Definition.Digest`); none of that is built.

**Inkuna only consumes snapshots.** Who may see a definition, and publishing one, are the source's business. An extension that offers publishing from the app does it with its own screen and a service bound through `Options.Bind`.

### Secret store

```go
// SecretStore keeps the values of the secrets inkuna.yaml declares, in place of the OS keychain.
type SecretStore interface {
	Get(ctx context.Context, name string) (string, error) // ErrSecretNotFound when it holds none
	Set(ctx context.Context, name, value string) error
	Delete(ctx context.Context, name string) error        // not an error when it holds none
}
```

- **In place of the keychain.** A build has at most one. With one registered, `app.New` gives it to `secrets.Resolver` where `secrets.Keyring{}` would go (`internal/app/extension_services.go`), so every secret Inkuna resolves, declares, stores, or forgets goes through it: a worker's or an MCP server's environment, the Linear key, and Settings' **Store**, **Remove value**, and **Forget**. A configuration save keeps it.
- **The environment still wins.** `Resolver.Resolve` reads the environment first and asks the store only for a name the environment leaves empty, as it does the keychain.
- **Checked first.** Inkuna checks a name is an upper-case environment variable name and refuses an empty value before the store is asked, as `secrets.Keyring` does. `ErrSecretNotFound`, or an empty value, is a missing secret; any other error is shown beside the secret, prefixed with the extension's name. Go enforces a 30-second deadline: each call runs on a goroutine of its own (`callExtension`), so a store that ignores its context still answers in time, as an error, and one that panics fails the call, with what it said going to the log, never to the person.
- **Its own source.** A value from the store reports the extension's name as its source (`secrets.Labeled`), where the keychain's is `keychain`, so Settings and `inkunactl config` say where it came from.
- **inkunactl.** It registers no extensions, so `inkunactl secret` and the setup wizard keep using the keychain.

### Notifier

```go
// Notifier receives every notification Inkuna asks the user to look at, beside the desktop one.
type Notifier interface {
	Notify(context.Context, Notification) error
}

type Notification struct {
	Title, Body string
	Kind        string // "input-required", "review-required", "completed", "failed", "tracker-failed"
	Reference   string // the run to open, or for input-required the inbox item
}
```

- **What the desktop gets.** `applyConfig` adds every registered notifier to a `notify.Multi` after Inkuna's own, the desktop notifier or, with `notifications.desktop` off, none, so each receives the same notifications in the same order whether or not the desktop shows them.
- **Never holds up a run.** Each notifier has a queue of its own and one goroutine that hands it notifications in order (`extensionNotifier`). While 64 wait, a new one is dropped and logged. A call is abandoned after 30 seconds, by Go, as a secret store's is, so a notifier that ignores its context costs each notification the deadline and the next one goes; an abandoned call that returns later can land after the ones behind it. An error is logged, never retried: a notification is a prompt to look, and what it points at is in the inbox and the run. At shutdown the queue takes no more, and what it holds is delivered for at most 5 seconds, across every notifier; then the call in progress is cancelled and the rest are dropped and logged, as is a notification sent after shutdown. The goroutine ends with it, so a process that opens and closes Inkuna more than once keeps none.
- **Content.** A notification's body is what the desktop shows: a run's title, the question a worker asked, or the tracker write that failed, so it can hold what a worker or a repository wrote. Inkuna does not filter it further, so a notifier that sends it off the machine sends that text with it.

### OpenTelemetry export

`pkg/otel` is an extension built on these points. It sends traces and metrics to an OpenTelemetry collector, or to Prometheus, as [ADR-020](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/020-opentelemetry-export.md) decides. A module that embeds Inkuna adds `otel.New()` to its extensions. Inkuna's own binaries never import it, and `TestInkunasBinariesLinkNoOpenTelemetry` checks that they link no `go.opentelemetry.io` package.

```yaml
extensions:
  otel:
    endpoint: https://collector.example.com:4318
    protocol: http/protobuf     # or grpc
    serviceName: inkuna
    maxAge: 168h
    traces:
      enabled: true
    metrics:
      enabled: true
      interval: 60s
      attributes: [project, agent, stage]
      prometheus:
        listen: 127.0.0.1:9464
```

- **What it registers.** The capability `otel.export`, and an event sink and a usage sink, `otel/events` and `otel/usage`. They are delivered to like any sink ([Delivery](#delivery)). `outbox.sinks.otel/events.kinds` can narrow the event sink to `run.finished`, `stage.finished`, `stage.result`, and `stage.error`, the only kinds that make spans or metrics. Other kinds are taken and dropped.
- **Configuration.** Every key is optional and decodes strictly. `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_PROTOCOL`, their per-signal forms, `OTEL_SERVICE_NAME`, and `OTEL_RESOURCE_ATTRIBUTES` override the section. Over HTTP, `endpoint` is a base: `/v1/traces` and `/v1/metrics` are added, as they are to `OTEL_EXPORTER_OTLP_ENDPOINT`. Header values come only from the environment (`OTEL_EXPORTER_OTLP_HEADERS` and its per-signal forms), never from `inkuna.yaml`. TLS settings come from the SDK's own variables too. No `OTEL_*` variable reaches a worker or a check (`TestNoOpenTelemetryVariableReachesAWorker`).
- **Off until it has somewhere to send.** With no endpoint in the section or the environment, and no `metrics.prometheus.listen`, the sinks take every record and send nothing, and the app logs that export is off. A capability's label is fixed when it is registered, before the section is read, so the view does not show the state.
- **Traces.** There is one trace per task. A run is a root span (`inkuna.run`), from its creation to its end. Each attempt is an `inkuna.stage` under it, remote agents and evaluation steps included. Each check is an `inkuna.check` under its attempt, made from the check's facts on its event ([architecture.md](architecture.md#run-event-log)). Each model call is an `inkuna.model_call` under the attempt its usage record names, under the run for a call stored before records named their attempt, and at the root of the task's trace for a planning call. IDs are derived from the record (`traceID` and `spanID` in `pkg/otel/ids.go`), so a redelivered record sends the same span. A run resumed after it ended sends its span again under the same ID. Spans carry IDs, outcomes, error codes, token counts, and costs, never the principal, a path, a tool's name, or any text. A stage attempt's span carries no tokens, since its end in the envelope has none: they are on its model calls.
- **Delivery.** Each record's span is exported before `Record` returns, so a collector that is down makes the sink refuse the record and the outbox retry it. The trace exporter's own retry is off, and an export times out after 30 seconds. A collector that takes the request but rejects the span (an OTLP partial success with spans rejected) would reject it again, so that is permanent too. An HTTP 4xx other than 401, 403, 408, and 429, or a gRPC `InvalidArgument`, is wrapped in `extension.Permanent`, and the record becomes a dead letter at once. A refused credential is retried, since fixing it lets the same record through. A record that ended more than `maxAge` before it is delivered is taken without being exported, and is counted in `inkuna.otel.records.skipped`. Without that, a usage sink's first backfill would send the data directory's whole history.
- **Metrics.** `inkuna.run.duration`, `inkuna.stage.duration`, `inkuna.check.duration`, and `inkuna.model_call.duration` are histograms in seconds. `inkuna.model_call.tokens` (by `inkuna.token.type`), `inkuna.model_call.cost` (US dollars, for calls with a known cost), and `inkuna.model_call.premium_requests` are counters. Temporality is cumulative, which Prometheus reads as it is. Metrics are recorded once a record's span is exported, so a refused record is not measured twice, and redelivered records are deduplicated in memory by record identity. Totals are kept in memory: a restart begins them again, and a record offered again after a crash can be counted twice. The usage sinks and `inkunactl usage export` stay the exact figures. Default attributes are the outcome, error code, call kind, cost source, token type, runtime, and model. `metrics.attributes` can add `project`, `agent`, and `stage`. Nothing else is ever a metric attribute.
- **Prometheus.** Metrics are pushed over OTLP every `metrics.interval` (`OTEL_METRIC_EXPORT_INTERVAL` overrides it), which an OpenTelemetry Collector or Prometheus's own OTLP receiver accepts. `metrics.prometheus.listen` also serves them at `/metrics` on that address, with no authentication. An address other than loopback exposes them to whoever can reach it. The app logs the address it serves. An address in use stops startup, naming it.
- **Its lifetime.** The providers are built at the first record, whose installation the resource names (`service.instance.id`), beside `service.name` and `service.version`. `pkg/otel` implements `extension.Closer`: shutting down the engine or quitting the app flushes pending metrics and closes the `/metrics` listener, and configuring again shuts down what the last configuration built first.

### Later points

| Point | Today | What it needs |
| --- | --- | --- |
| Tracker provider | `domain.Tracker`, chosen by a switch on the kind in `internal/tracker/open.go` | Public mirrors of the issue, fields, and draft types; a provider keyed by kind; `tracker.yaml` accepting a registered kind. Every write still goes through `tracker.Guard`. |

**Runtimes have no extension point yet.** `runtime.AgentRuntime` carries `RunRequest`, `RunResult`, and the whole event model, which would make most of the engine public. Self-hosted models are already reachable as runtimes declared in `inkuna.yaml` ([configuration.md](configuration.md#declaring-runtimes)). [ADR-001](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/001-headless-engine-api.md) allows a narrower point: a `pkg/extension` interface with public types only, read-only stages first, under the same permissions, routing, limits, and cancellation as every other runtime. It is not built.

## Storage

Each machine keeps its own SQLite database today, whatever extensions are registered. `internal/app` holds a concrete `*storage.Store` and calls more than a hundred of its methods. Its SQL is SQLite's (`json_each`, pragmas, and a migration history of its own), and much of what it holds only means something on the machine that made it: worktrees, CLI sessions, runs in flight, kept worktrees, viewed markers.

[ADR-009](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/009-store-behind-an-interface.md) moves the store behind an internal interface, one area at a time, starting with the run event log. Backends are built into Inkuna, `inkuna.yaml` chooses one, and SQLite stays the default. Another database may then be the real store. The store is not an extension point: a module that embeds Inkuna cannot register a backend until a later record makes the interface public.

What leaves the machine is records, through the outbox, and nothing else:

```mermaid
flowchart LR
    App["internal/app"] -- "a row and its outbox row,<br/>one transaction" --> DB[("SQLite")]
    DB -- "delivery loop, in order,<br/>retried until accepted" --> Sinks["UsageSink, AuditSink, EventSink"]
    Sinks -- "UsageRecord, AuditEvent, event.Event" --> Out["wherever the extension sends them"]
```

- **The tables.** Migration 035 adds `installation` (a random ID made once per data directory, which every record carries), `outbox` (each record, as JSON, with the usage row it came from), `outbox_sinks` (how far each sink got, its last error, and its refusals in a row), and `outbox_backfills`. Migration 047 adds `outbox_dead_letters`, and to `outbox_sinks` the record the sink is refusing and when it began, the kinds it is narrowed to, whether the last start registered it, and how many dead letters were discarded. Migration 048 rebuilds `outbox` and `outbox_sinks` to allow the `event` kind, keeping the highest outbox ID ever given, so an ID a sink has seen is never given again after pruning. No foreign key reaches them, so deleting history leaves them alone.
- **The public types are the wire contract.** `UsageRecord` and `AuditEvent` are versioned with `pkg/extension`, and `event.Event` by its `schemaVersion`, so whatever receives them can tell which Inkuna versions it serves.
- **Credentials stay out of the data.** An extension's tokens live in the OS keychain or the environment, never in `inkuna.yaml` or SQLite, and never reach a worker.

## Configuration

`inkuna.yaml` decodes strictly (`KnownFields`), so an extension cannot add a key of its own. Instead it has one section, keyed by extension name, whose body the extension decodes strictly itself:

```yaml
extensions:
  example:
    endpoint: https://records.example.com/inkuna
```

An extension that implements `extension.Configurable` receives its section through `Configure(yaml.Node) error`:

- **When.** Once, in `app.New`, after every extension has registered and `inkuna.yaml` has been read and validated, and before the app opens. Each configurable extension is called in registration order, with the zero `yaml.Node` when the file has no section for it, so it can keep defaults or refuse to start unconfigured. Refusing an absent section also stops a first launch before the setup wizard has written the file, so an extension that can start without settings should.
- **Errors.** An error stops startup as an invalid `inkuna.yaml` does, prefixed with the file and the section: `…/inkuna.yaml: extensions.example: endpoint must use https`. A section for a registered extension that does not implement `Configurable` is refused the same way, since nothing would read it.
- **Strict decoding.** `extension.DecodeConfig(section, &settings)` decodes the section with unknown keys refused, as everywhere else in the file, and reports the lines they have in `inkuna.yaml`, both of them for a duplicate key. `yaml.Node.Decode` alone cannot refuse unknown keys. The zero Node or an empty section leaves `settings` as it was.
- **Saves.** `config.File.Extensions` keeps each section as a `yaml.Node`, comments included, and is never sent to the view. Aliases are expanded when the file is read (`internal/yamlnode`), so a section stands alone: a save encodes the sections apart from the rest of the file and in sorted order, where a kept alias could name an anchor that is gone or written after it. An alias inside the node it names, or one expanding past 16384 nodes, is refused like any other parse error. A Settings save keeps every section as it was loaded, as it keeps `remoteAgents`, so a section changes only by editing the file, and takes effect at the next start.

**An extension that is not in the build.** A section whose name no extension in the build has is kept and ignored, and Doctor reports it as `Extension <name>`: missing, naming the section. Refusing to load would be what strict decoding suggests, but the same `inkuna.yaml` is read by builds without the extension: `inkunactl`, which registers none, Inkuna's own app opening an embedding product's data directory, and an older build of the product. Each of them must still open the data directory and keep the section when it saves. A misspelt name is the cost, and Doctor is where it shows.

An extension's secrets follow the existing rules: they are declared under `secrets`, and resolved from the environment and then the store. They are never exported to a worker unless a runtime or MCP server declares them.

## The view

The frontend is something another bundle can import:

```ts
// frontend/src/extension.tsx
export type ExtensionViewID = `${string}.${string}`; // a capability ID

export interface ExtensionView {
  id: ExtensionViewID;          // the capability Go reports for this screen
  label: string;
  group: "work" | "configure";  // listed after Inkuna's own screens in that group
  glyph?: string;               // beside the label, and alone in the narrow sidebar; "•" by default
  render(): React.ReactNode;
}
export function renderInkuna(root: HTMLElement, views: ExtensionView[]): Root;
```

`main.tsx` calls `renderInkuna(root, [])`. An embedding frontend imports `extension.tsx` from its Inkuna checkout, passes its views, and builds its own bundle, which `Options.Assets` serves. `renderInkuna` refuses two views with one ID, since only one could ever be shown, and returns the React root so a test can unmount it.

- **Gated by Go.** A view is listed and rendered only while Go's `Capabilities()` binding reports its ID, so a build that lacks the extension never shows its screen. With no views the app never asks, and shows only Inkuna's own screens.
- **Navigation is data.** `frontend/src/navigation.ts` holds Inkuna's screens, which are never gated, and adds each shown extension screen at the end of its group. The `View` union in `types.ts` is `BuiltInView | ExtensionViewID`. Go namespaces every capability by its extension, so a capability ID always has a dot and never equals a built-in view's name.
- **No second copy of a rule.** The view keeps no copy of any rule: extension screens show Go's reasons as Inkuna's own do.

## Invariants

| Invariant | Where Go enforces it |
| --- | --- |
| An extension never loosens a decision. | Policies run only after Go's checks pass, and can only refuse. |
| A policy failure refuses. | `askPolicy` (`internal/app/policy.go`) treats an error, a panic, or a timeout as a refusal; `internal/app/policy_test.go` covers allow, refuse, error, and timeout at every point, and that a policy is not asked about what Go refused. |
| No secret reaches a model or a sink. | Records are built from persisted, redacted rows; extension secrets resolve like any other. |
| A slow or failing notifier never holds up a run. | Each notifier is fed from its own bounded queue by its own goroutine, and each call is abandoned at its deadline whether or not the notifier watches its context; `internal/app/extension_services_test.go` notifies past the queue with a notifier that never answers, and past a call that ignores its context, and shuts a service down three times with a notifier that never answers, leaving no goroutine. |
| The environment wins over any secret store. | `secrets.Resolver` asks the store only for a name the environment leaves empty; `internal/app/extension_services_test.go` checks a registered store is not asked. |
| A slow or failing sink never holds up a run. | Records are queued in SQLite and delivered by a loop per sink; a `Record` call is bounded and runs apart from the loop. `internal/app/outbox_test.go` runs a workflow to the end with one sink hung and another refusing, and `outbox_deadletters_test.go` with a hung sink past its backlog cap. |
| No sink grows the outbox without bound or stops its own delivery for good. | A record a sink cannot take becomes a dead letter; the caps and retention are applied apart from the loops (`Store.CapOutbox`, `Store.PruneOutbox`). `internal/storage/deadletters_test.go` checks that neither deletes a record a sink still needs. |
| Delivering again never counts twice. | A record has one ID at every offer. `TestRepeatedDeliveryCountsOnce` offers every record again after a lost acknowledgement, a late one, and a crash, and a sink that keeps records by ID ends with the store's totals exactly, and an event sink that keeps events by installation, run, and sequence with each run's events once, as `RunEvents` reads them. |
| An event sink is given what the log wrote. | `Store.appendFacts` queues each event as `RunEvents` reads it back, in the transaction that writes it; `internal/storage/outbox_events_test.go` takes a run through its life and compares every queued event with the log. |
| A usage sink never misses a call. | `RecordUsage` writes the outbox row in the usage row's transaction; history deletion does not touch the outbox. |
| A usage record carries no prompt or content. | `UsageRecord` has no field for one; it is built from the usage row's counts and figures. |
| A principal never reaches a model. | Prompts are built without it; it goes only to records and policies. It is stored in its own columns, never in a task's spec, and `internal/app/identity_test.go` checks every prompt of a task planned and approved under a provider. |
| A source definition is checked like a local file and granted no more. | Each kind goes through the parser and checks its local file does (`catalog.FromSource`, `internal/catalog/source_test.go`); MCP servers and secrets must be declared in `inkuna.yaml`. |
| An enforced definition is never applied as anything weaker. | `sources.Read` refuses the project's plans for an enforced definition, or one of a mode or kind the build does not know, at planning and at approval, from a kept snapshot when the source cannot be reached; `internal/app/sources_test.go` covers each mode. |
| No shell, no push, no provider permission bypass. | Unchanged: extensions get no hook into how commands run. |
| A point with nothing registered changes nothing. | Each point returns early without one: `decide` asks no one, nothing is written to the outbox and no delivery loop runs, `readSources` asks no one, and the keychain stays the secret store. Inkuna's own binary and the test suite run with no extensions. |
| `pkg/` names no `internal/` type. | `pkg/inkuna/publicapi_test.go` reads every `pkg/` package as the compiler type-checked it (`go list -export`) and fails when an exported identifier, field, or method refers to a type in an `internal/` package. |
| The API works from outside the module. | `examples/embed/`, a separate module with a `replace` of this one, builds a binary from `pkg/` alone in `task ci` (`build:example`), registering a sample extension with a capability, an audit sink, an event sink, a policy, and an `extensions:` section under its own product. |

## Stability

`pkg/inkuna`, `pkg/engine`, and `pkg/extension` are the only public API. While the module is `v0`, a breaking change to them is allowed but called out in the release notes. No check compares the API with the last tag: `publicapi_test.go` checks only that `pkg/` names no `internal/` type. A breaking change is removing or changing an exported identifier, or adding a method to an interface an extension implements. Adding a `Registrar` method, an `Options` field, or a new interface is not one. Neither is a new `DefinitionMode` or `DefinitionKind`, since a build that does not know one refuses rather than misreads it, nor a new field on `UsageRecord` or `AuditEvent`, which a receiver must accept as JSON it may ignore.

## Open questions

- **An embedding binary's `inkunactl`.** Should `pkg/inkuna` also export the CLI (`RunCLI(args, Options)`), so its writes (`tasks delete`, `branch new`, catalog adds) pass through registered policies, and its catalog asks the sources rather than reading what the app kept? Until then, policies govern the app only.
- **How stale an enforced snapshot may be.** Should a cached snapshot holding `enforced` definitions expire, refusing plans until the source is reached again, and after how long?
- **Enforced rules and gates.** Matching an enforced rule first replaces a repository's flow. What may be wanted instead is a required stage, such as a security review, inserted into whichever flow matched. That needs its own design before enforcement is applied, and may be a fourth kind rather than a rule.

## What is not built

Everything above is built except:

- **The `shared` and `enforced` modes.** `pkg/extension` defines them, and `sources.Read` lists a shared definition as not applied and refuses plans for an enforced one ([Definition sources](#definition-sources)).
- **Tracker providers.** Trackers are chosen by kind inside `internal/tracker` ([Later points](#later-points)).
- **A CLI entry for an embedding binary.** `inkunactl` registers no extensions ([Open questions](#open-questions)).
- **Narrowing policies.** A policy can only refuse ([Policy](#policy)).
- **An API diff check.** Nothing compares `pkg/` with the last tag ([Stability](#stability)).

Each is added when an extension needs it, and a new point comes with a no-op default and tests ([Embedding Inkuna](#embedding-inkuna)).
