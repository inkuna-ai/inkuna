---
title: "ADR-013: A rerun's plan is stored as its own plan, and its approval may resume the run in place"
lastUpdated: 2026-12-17
author: Brandon Manning
tags: [architecture, engine, storage]
status: current
---

# ADR-013: A rerun's plan is stored as its own plan, and its approval may resume the run in place

The issue that needs this decision: #114. It amends [ADR-011](011-approvals.md), whose approval starts one new run, and [ADR-012](012-engine-on-local.md), whose `Revise` stores the task's one plan.

## Context

A person reruns a stopped run by approving a plan for it: the plan the run ran, as they edit it. On the desktop, `PlanRerun` built that plan from the run each time and stored nothing, until #131 moved it onto `Engine` (below). `RerunWorkflowRun` then either resumes the run in place, under the edits, or starts it over as a new run from an approval.

The engine's `Plan` takes `From`, a stopped run, and its `Start` takes `Resume`, saying how ([ADR-010](010-engine-public-types.md)). For `Plan`, `Revise`, and `Approve` to name a rerun's plan by ID and digest, as they name any plan, it must be stored. Two things are not settled:

- **Where it is stored.** The task's workflow row is the plan the desktop, start-over, and history read. A second plan there would be read as the task's.
- **What an approval of it starts.** ADR-011's approval starts one new run. A resume in place starts no run: it moves the stopped one into its next round.

## Options

**Where a rerun plan is stored.**

- *Its own table* (chosen): the task's workflow row is left alone, so the desktop and start-over are unchanged. Revise, Approve, and plan reads learn a second kind of plan.
- *A new workflow of the task:* Revise and Approve work as they are, but a task then has several workflows, and the history and desktop views assume one.

**What an approval of a rerun plan starts.**

- *Either, by `Resume.StartOver`* (chosen): starting over makes a new run, as the desktop does; otherwise the stopped run resumes in place under the approved plan, and the approval is spent with that round.
- *Starting over only:* smaller, but a caller could not resume a stopped run with changed staffing.

## Decision

**A rerun's plan is stored in its own table, and an approval of one starts it over or resumes the run in place.**

- **`rerun_plans`** holds each rerun plan: its own ID, the run it reruns, that run's task, the plan as revised, and its notes. It is deleted with its run or its task.
- **`Plan` with `From`** stores the stopped run's plan, as it ran, as a new rerun plan. The run must have stopped: failed, cancelled, or interrupted. Its summary names the run in `From`, and its digest is its document's ([ADR-012](012-engine-on-local.md#one-digest)).
- **`Revise`** of a rerun plan rebuilds it from the plan the run ran and the person's edits, as the desktop's rerun screen does, and stores the rebuild compare-and-swap on its digest. It takes the workflow's start reservation, as a first plan's does.
- **`Approve`** of a rerun plan names the digest the caller saw. The rerun plan is the approval's base (`plan_approvals.rerun_plan`), so a revision of it after the approval refuses the start with `ErrPlanChanged`, as for a first plan. The run must still be stopped.
- **`Start`** of a rerun plan's approval must say how, in `Resume`, in the round the person saw the run stop in. One of any other approval must not.
  - With `StartOver`, it starts a new run from the approval, as any start does. The stopped run is left as it was.
  - Without it, it resumes the stopped run in place under the approved plan, as a resume under an edited plan does. The approval is checked as a start checks it, the policies are asked at `run.start`, and the approval is spent in the transaction that starts the resumed round. Its `Run` is the resumed run. Refused before that, it stays pending.
- **The desktop goes through `Engine` (since #131).** Its rerun screen plans the rerun with `Plan` (`From` the stopped run), so the plan is stored here; each edit is a `Revise` of it, from the digest the screen last saw; and **Rerun** approves it and starts from the approval with `Resume`, for a resume in place and for starting over alike, so both spend an approval as a headless caller's do ([ADR-014](014-desktop-engine-migration.md)). What the screen shows beside the plan, what resuming would do, is read from the service until `*Local` serves it.

## Consequences

**Easier:**

- A caller reruns a stopped run as it plans a task: plan, revise, approve, and start, each under an operation ID.
- An approval is spent once whether it starts a run or resumes one, so a rerun is never started twice from one approval.

**Harder:**

- Plans are read from two tables. A rerun plan's workflow keeps the ID of the plan it reruns, so it is named by the rerun plan's ID, never by its workflow's.
- The desktop and a headless caller rerun the same way: a stored rerun plan, revised under its digest, approved, and started.

**What must stay true, and where Go checks it:**

| Guarantee | Checked by |
| --- | --- |
| A rerun plan is planned, revised, approved, and started over, each repeated under its operation ID | `pkg/engine` `TestARerunIsPlannedRevisedApprovedAndStartedOver` |
| A resume in place spends the approval with the resumed run, and is not repeated from it | `TestARerunResumesTheRunInPlace` |
| A revision after the approval refuses the start | `TestARerunPlanRevisedAfterItsApprovalIsNotStarted` |
| Only a stopped run is rerun, and only a rerun's approval says how | `TestOnlyAStoppedRunIsRerun` |
| A rerun plan is deleted with its run or its task | `internal/storage` delete tests |

**Revisited** in #131: the desktop moved onto `Engine` and stores its rerun plans here too, which this decision already allowed for.
