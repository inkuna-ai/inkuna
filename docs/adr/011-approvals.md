---
title: "ADR-011: An approval is its own step, bound to the plan, the policy, and the person"
lastUpdated: 2026-12-16
author: Brandon Manning
tags: [architecture, engine, security]
status: current
---

# ADR-011: An approval is its own step, bound to the plan, the policy, and the person

The issue that needs this decision: #102. It amends [ADR-010](010-engine-public-types.md): it adds `Approve` to the `Engine`'s methods, and `Start` names an approval rather than a plan.

Amended by [ADR-012](012-engine-on-local.md): an approval binds the plan document's canonical digest, the one `Plan` returns. Amended by [ADR-013](013-rerun-plans.md): an approval of a rerun plan may resume the stopped run in place rather than start a new one.

## Context

On the desktop, a person approves a plan by pressing **Approve & run**. The view sends the plan, as they edited it, to `StartWorkflow`. Go then:

- validates the plan and asks the policies (`plan.approve`);
- refuses it if a shared stage or MCP server changed since it was planned (`StageDigests`, `MCPServerDigests`);
- starts it.

The approval is not recorded anywhere. It is the act of starting. The `approvals` table from the first migration has never been written.

Without the desktop's screen, an approval arrives as data: a CLI's flag, a request from another process. It must not be possible to use it for anything but what the person saw:

- a plan that changed after they looked at it;
- a plan they never saw;
- the same plan a second time;
- the same plan after the rules that govern it changed.

[ADR-010](010-engine-public-types.md) names a plan's version by its digest, and `Start` takes the plan's ID and digest. That binds the start to a version of the plan, but not to an approval: nothing records who approved it, against which rules, or whether it was already used.

The same holds for a run's stage decisions: a review, a permission, a sign-in, a paused check, a question's answer. An answer must be for the decision the person saw, in the run and round they saw it.

Some things must stay true:

- **Go is the only validator.** A policy can refuse, never allow ([architecture.md](../architecture.md#trust-boundaries)).
- **Who is acting comes from the `IdentityProvider`,** as every decision's principal does today ([extensions.md](../extensions.md)).
- **A request that changes state carries an operation ID** ([ADR-001](001-headless-engine-api.md#retries-and-operation-ids)).

## Options

**1. Start is the approval.** `Start(plan, digest)` records an approval and the run together.

- No new verb.
- An approval cannot exist before the start that uses it, so nothing can be approved now and started later, or by someone else. There is no "stale approval" either: only a stale digest.
- Policy is checked once.

**2. An approval is its own step.** `Approve(plan, digest)` records an approval bound to what it approves. `Start(approval)` checks the approval, and the policies, again, and uses it.

- A new verb in `Engine`. Nothing implements `Engine` yet, so adding it now breaks no one.
- An approval can be held, used later, used by a caller the configuration allows, withdrawn, or found stale.

## Decision

**Option 2.** An approval is its own step, recorded by `Approve`, and `Start` takes an approval.

### The methods

`Engine` gains one method, and `Start`'s request changes:

```go
type Engine interface {
	// ...ADR-010's methods...
	Approve(ctx context.Context, request ApproveRequest) (Approval, error)
}

type ApproveRequest struct {
	SchemaVersion int
	OperationID   OperationID
	Plan          PlanID
	Digest        string // the version the person saw
}

type StartRequest struct {
	SchemaVersion int
	OperationID   OperationID
	Approval      ApprovalID // in place of ADR-010's Plan and Digest
	Resume        *ResumeFrom
}
```

`ApprovalID` is a typed, opaque string, as ADR-010's other IDs are. The `Engine` then has twelve methods.

### What an approval is

```go
type Approval struct {
	SchemaVersion int
	ID            ApprovalID
	Plan          PlanID
	Digest        string // the plan's version, as the person saw it
	PolicyDigest  string // what else governs the run ([The policy digest](#the-policy-digest))
	Approver      string // the approving person's principal ID
	ApprovedAt    time.Time
	State         ApprovalState // pending, used, withdrawn
	Run           RunID         // set once used
}
```

- **Approve checks the plan as starting it does today.**
  - It validates the plan and the digest.
  - It asks the policies at `plan.approve`, with the approver as the principal. A policy that refuses refuses the approval.
  - It refuses a plan whose shared stages or MCP servers changed since planning.
- **An approval lasts until it is used, or until something it is bound to changes.** There is no time limit. A plan approved last week still starts if nothing it is bound to has changed.
- **It starts one run.** `Start` spends it in the same transaction that records the run. A second `Start` with it is refused, unless it repeats the first one's operation ID, which returns the first run. A rerun is planned and approved again.
- **Its approver may withdraw it before it is used.** `(*Local).WithdrawApproval` does it. A withdrawn approval is refused at `Start`. `Engine` gains a verb for it only when a caller needs one.

### Starting from an approval

`Start` refuses, with a `*Refusal` that says which, when any of these hold:

- **The approval is not pending.** It was used, or withdrawn. The refusal code is `state`.
- **The plan moved on.** Its current digest is not the approval's: someone revised it after the approval. The error is `ErrPlanChanged`.
- **The policy digest changed.** What governs the run is not what it was at approval. The code is `approval`, and the reason names what changed.
- **The starter is not allowed.** The starter must be the approver, or a principal `inkuna.yaml` names under `approvals.starters`. Go makes this check. It is not a policy's to allow.
- **A policy refuses at `run.start`,** a new decision point. It carries the approver and the starter.
  - Policies are asked again because the time between approving and starting is when an organization's rules may have changed in ways the policy digest cannot see, such as a policy's own state.
  - `plan.approve` is not asked again: it was asked about this plan, by this person.

The run records both principals: the approver (`approved_by`, as today) and the starter. An approval used by its own approver records the same principal twice.

### The policy digest

The policy digest is one SHA-256 over what decides what a run may do, besides the plan, in a fixed order:

1. the repository's rules file, the one planning reads (`.inkuna/rules.yaml`, or the file `inkuna.yaml`'s `repositories[].rules` names), as its path and bytes, or its absence; and its tracker settings as a run resolves them (`.inkuna/tracker.yaml`, the tracker `branching.yaml` names, and `inkuna.yaml`'s tracker override for the repository);
2. `inkuna.yaml`'s runtime and MCP server declarations, in canonical form;
3. the plan's `StageDigests` and `MCPServerDigests`;
4. the registered policies' names, sorted.

`Approve` records it, and `Start` computes it again. A change to any of these between them refuses the start, and the reason says which. The digest says nothing about a policy's own state, which is why `Start` asks the policies again at `run.start`.

### Stage decisions

Every stage decision is bound the same way: a review's approval or request for changes, a permission, a sign-in, a paused check, and a question's answer.

- **An answer names its decision** (ADR-010's `DecisionID`). The engine refuses it unless that decision is still pending, and still belongs to the run and stage it names, in the run's current round. An answer meant for an earlier round, another run, or a decision someone else already answered is refused with the reason.
- **An answer is recorded with who gave it,** beside the decision, as the run records who approved it.
- **The policies are asked as they are today:** `review.approve`, `permission.grant`, and the rest.

### The desktop

**Approve & run** stays one button, which makes two calls. It approves the plan the person sees, then starts from that approval at once. Nothing changes for the person. The approval is recorded and checked as any other. Since #130 the desktop makes them through `Engine.Approve` and `Engine.Start`, each under its own operation ID, after storing any edit the screen sent that the engine had not, so the approval names what the person saw ([ADR-014](014-desktop-engine-migration.md#4-desktop-engine-semantics)). `(*Local).WithdrawApproval` takes back a pending approval; the service no longer binds it.

### Left open

| Question | Settled by |
| --- | --- |
| The approvals' storage: a new table or the unused `approvals` table, behind the store's interface ([ADR-009](009-store-behind-an-interface.md)) | the issue that builds the binding (#103) |
| A withdraw verb in `Engine` | a caller that needs one |
| Who may withdraw another person's approval | ADR-002, with who may read and decide what in a hosted engine |
| Approving a plan once for several runs | a later record, if a recurring job needs it |

## Consequences

**Easier:**

- A plan is approved by a person, against named rules, once. Its approval can be checked, held, withdrawn, and found stale by any caller.
- A CLI or another program can start what a person approved, where the configuration allows it, and the run says who did each.
- An answer to a stage decision cannot land on another run or round.

**Harder:**

- **Two calls where there was one.** The desktop, the CLI, and a client each approve, then start.
- **The policy digest has to be computed the same way twice,** from files that may be read at different times. A change to what it covers changes every pending approval's digest.
- **`run.start` is a new decision point.** A policy that refuses every point it does not know now refuses every start, which is the safe way for it to fail.

**What later work must keep true, and where Go enforces it:**

| Rule | Where Go enforces it |
| --- | --- |
| A start uses a pending approval, once, in the run's transaction | a storage contract test: two starts from one approval, one wins |
| A start from a changed plan, a changed policy digest, a withdrawn or used approval, or a starter not allowed is refused | service tests, one per case |
| A stage answer is refused unless its decision is pending, for its run, stage, and round | service tests for a stale answer, one for another run, and one from an earlier round |
| The `Engine` has the methods ADR-010 and this record decide | `pkg/engine`'s method list test |
