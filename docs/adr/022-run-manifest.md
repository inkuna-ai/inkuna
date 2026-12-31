---
title: "ADR-022: A run's time splits into parts that add up, and a run manifest ties its result to a configuration and a patch"
lastUpdated: 2026-12-30
author: Brandon Manning
tags: [architecture, engine, storage, cli]
status: current
---

# ADR-022: A run's time splits into parts that add up, and a run manifest ties its result to a configuration and a patch

The issue that needs this decision: #239, for INK-34. The code follows in its own issues.

## Context

A benchmark compares runs of the same tasks under different configurations. For each run it needs how long the agents worked as opposed to how long the run waited for a person, exactly which configuration it ran under, and which patch it produced. Anyone comparing two of their own runs needs the same.

Inkuna records much of this already: the run event log has when a run was created, started, waited, was decided, and finished ([ADR-009](009-store-behind-an-interface.md)), each call has its usage and cost ([ADR-018](018-normalized-usage.md)), and a run has its elapsed and active time ([ADR-021](021-run-limits.md)). What is missing:

- **Planning time is not stored,** nor how long a plan waited for its approval.
- **The log does not always say when a run was queued.** `run.started` is logged once per round, so a run that queues again after a review is approved shows no second wait.
- **Nothing says why a round started.** Failed checks, a request for changes, and a resume all just raise the round's number.
- **A stage's attempt includes its wait for another stage to finish writing.** Stages that write take turns, and the attempt starts before its turn comes.
- **The configuration is not recorded as one value.** The approval's policy digest ([ADR-011](011-approvals.md)) is close, but it covers the rules file's absolute path, so the same configuration in two workspaces has two digests.
- **The version of the agent's CLI is not recorded.**
- **The patch has no hash.** The diffs Inkuna shows detect renames and read the person's git settings, so their bytes can differ between machines.

What constrains the answer:

- **A measurement that is not available is null, never zero.** ADR-018 and ADR-021 already hold to this for cost.
- **The envelope holds facts, never text.** The manifest will be shared further than a log, so it follows the same rule.
- **Adding a kind or an optional field to the envelope keeps `schemaVersion` 1.** Adding to a closed set does not.
- **The benchmark's runner and grader are outside Inkuna.** Inkuna does not know which experiment a run belongs to, or whether its patch passes hidden tests.

## Options

**How time is split when stages overlap:**

1. **Parts that never overlap.** Each moment belongs to one part, so the parts add up to the elapsed time.
2. **A sum for each kind of work.** Two stages running together count twice, so the parts can exceed the elapsed time.
3. **Both.** More figures to explain and keep correct.

**What the manifest does with fields Inkuna cannot know:**

1. **Writes them as null,** so the whole run record is there for the runner to fill in.
2. **Leaves them out,** and documents which fields map to the run record.
3. **Takes them as flags** and copies them in. Inkuna would then vouch for values it cannot check.

**What is kept of the patch:**

1. **Its hash.** The patch is written on request, from the repository.
2. **The hash and the patch,** in Inkuna's data directory. Source code is then kept longer than its branch.

**Where the figures come from:**

1. **Computed from stored facts when the manifest is read.** The facts that are missing are added to the log.
2. **Added up while the run works,** in counters on the run. A counter cannot be checked or corrected later.

## Decision

Option 1 in each case.

### The parts of a run's time

`time.totalMs` runs from when planning started to the run's last recorded finish, or to now for a run that has not ended. Every moment of it is in exactly one part:

| Part | What it holds |
| --- | --- |
| `planningMs` | From the request for a plan until the plan was saved |
| `planApprovalMs` | From then until the run was created |
| `queueMs` | The run was ready and waited for a task slot |
| `executionMs` | A stage that is not a check worked, for the first time in the run |
| `checkMs` | An evaluation stage ran its checks, for the first time in the run |
| `remediationMs` | A stage worked again because checks failed or a person requested changes |
| `retryMs` | A stage or a model call was made again for any other reason |
| `waitingMs` | The run waited for a person: an answer, a permission, a sign-in, a paused check, or a review |
| `stoppedMs` | The run had ended and was later continued, or Inkuna was not running |
| `otherMs` | The rest: preparing the worktree and moving between stages |

The parts after `planApprovalMs` add up to `elapsedMs`, the run's own time since it was created, which `pkg/engine.Run` already reports.

- **Overlaps.** When two stages do different things at once, the moment goes to the first that applies of: execution, check, remediation, retry, waiting. So a run counts as waiting, or as retrying, only when nothing else was moving it forward.
- **A stage with an open gate is waiting, not working.** Its attempt is still open, but its time is left out from the gate's `run.waiting` to its `run.decided`.
- **Active time is a different figure.** ADR-021 stops the clock while any gate is open, even when another stage works beside it. The manifest reports `activeMs` as it is, and it need not equal a sum of parts.
- **After a crash,** the time from the run's last logged event until Inkuna marked it interrupted is `stoppedMs`. When Inkuna stopped is not known, so work in that stretch that logged nothing is counted there too.
- **Planning belongs to the first run started from a plan.** A second run from the same plan, and a rerun, have `planningMs` null, and their total starts at `planApprovalMs`. The planning calls' tokens and cost follow the same rule, so adding up runs never counts planning twice.

Each stage is listed beside the parts, with its attempts. An attempt has its round, outcome, error code, `queuedMs` (from when the stages it depends on were done until it started), `durationMs`, and `waitingMs`. These overlap between stages and are not expected to add up.

### Retry and remediation

Each round has a **cause**, an open set:

| Cause | The round started because | Stages that run again count as |
| --- | --- | --- |
| `start` | The run started | — |
| `checks` | Checks failed and were sent back to a stage | Remediation |
| `changes` | A person requested changes | Remediation |
| `check-rerun` | A person asked for the checks to be run again | Retry |
| `resume` | A person resumed a stopped run | Retry |

Only a stage that already had an attempt in the run counts as running again. One that a later round reaches for the first time is execution or a check, whatever caused the round. Within an attempt, a model call Inkuna starts again for the same turn, such as when a session cannot be resumed, is a retry.

### What is recorded

- **`run.queued` and `run.dequeued`,** two new event kinds: the run began to wait for a task slot, and got one. They are logged in the transaction that changes the run's state, each time it happens.
- **`cause`,** a new optional field on `run.started`.
- **When planning started and finished,** on the plan.
- **Stages that write take their turn before their attempt starts,** so the wait is the stage's `queuedMs` and not its work.

A run from before these are recorded has `time.parts` null. It is never given an approximation.

### The configuration hash

`configuration.hash` is a SHA-256 over a sorted list of named parts, each with its own digest, so two runs that differ can say in what. The manifest lists the parts. It covers what was configured:

- the repository's rules, agents, skills, and tracker settings, and the shared definitions they use, by content;
- what `inkuna.yaml` and the environment set that changes what a run does: the runtimes, MCP servers, orchestrator, concurrency, timeouts, context budgets, and the run's limits;
- the project's default runtime;
- the routing policy and the pricing table;
- the names of the registered policies.

It leaves out:

- **Paths and names of this machine and project,** so two workspaces with the same configuration have the same hash.
- **The task and the plan,** so an arm of a benchmark has one hash across its tasks. The plan's digest and each stage's agent, runtime, model, and effort are in the manifest beside it, and `plan.revised` says whether a person edited the plan.
- **Secret values.** They are never hashed, not even as part of a larger value, since a hash of a short secret can be guessed.
- **Versions of programs.** Inkuna's version and each runtime's are their own fields.

Files can change between a run's rounds, so the hash is recorded when the run starts and each time it is continued. The manifest lists each with the round it took effect in.

**Runtime versions.** When a run starts or continues, Go asks each runtime its plan uses for its version, as the health check does, and records the answers. One that does not answer in time is null and does not hold up the run.

### The patch hash

The patch is the difference between the run's base commit and its last recorded commit. Commits a person made between the two are part of it. `patch.sha256` is over the exact bytes of one fixed `git diff`: binary changes and full object names included, no rename detection, three lines of context, and no settings read from the person's or the machine's git configuration.

- **Stored with each commit.** Inkuna commits after each stage that writes, so the hash is there however the run ends, and it survives removal of the branch.
- **The tree beside it.** `patch.tree` is the last commit's git tree, which names the resulting files whatever version of git wrote the patch. Applying the patch to `patch.base` gives that tree.
- **No changes is a measurement.** A run that had a workspace and committed nothing has the hash of an empty patch. A run that never had a workspace has a null `patch`.
- **Uncommitted work is not in the patch.** A stage that fails before its commit can leave some. `patch.uncommitted` says whether the worktree had any when the run last stopped, and is null when that is not known.
- **Written on request.** The patch is made again from the repository and written only when its hash matches the stored one. Otherwise, or when the commits are gone, the request fails and says why.

### The manifest

```json
{
  "schemaVersion": 1,
  "run": "run-…", "task": "task-…", "plan": {"id": "workflow-…", "digest": "…", "revised": false},
  "final": true,
  "state": "completed",
  "inkunaVersion": "0.5.0",
  "configuration": {"hash": "…", "parts": {"rules": "…"}, "rounds": []},
  "routingPolicyVersion": 2, "pricingVersion": 2,
  "runtimes": [{"name": "claude", "version": "…"}],
  "time": {"totalMs": 0, "elapsedMs": 0, "activeMs": 0, "parts": {}},
  "rounds": [{"round": 1, "cause": "start"}],
  "stages": [],
  "decisions": [],
  "usage": {},
  "patch": {"base": "…", "head": "…", "tree": "…", "sha256": "…", "uncommitted": false},
  "record": {}
}
```

- **Facts only.** It holds IDs, versions, digests, counts, times, and closed or documented sets of codes. It has no titles, prompts, answers, error messages, branch names, or paths.
- **Reason codes** are the envelope's: each attempt's outcome and error code, each decision's gate kind and verdict, the limit a run stopped at, and each round's cause.
- **A missing measurement is null.** Every key in this version is always present.
- **`final` is false** for a run that has not ended. Its figures are up to now. An ended run can still be continued, and its manifest then changes.
- **Compatibility** is the envelope's rule: a new field or a new value in an open set keeps `schemaVersion` 1. Removing or renaming one, or changing what it means, does not.

`record` is the benchmark's run record, with its names:

| Field | Value |
| --- | --- |
| `experiment_id`, `task_id`, `arm_id`, `repetition`, `seed` | null: the runner's. Inkuna's own task ID is `task` |
| `repo_sha` | `patch.base` |
| `config_hash` | `configuration.hash`, or null when the rounds had different ones |
| `runtime_version`, `model_id` | The one that every worker call used, or null when there were several. `runtimes` and `stages` list them |
| `started_at`, `duration_ms` | When the total time starts, and `time.totalMs` |
| `status` | `state` |
| `input_tokens` | Fresh input and cache writes |
| `cached_tokens` | Cache reads, so the two add up to everything the models read |
| `output_tokens`, `reasoning_tokens` | As ADR-018 counts them. Reasoning is part of output |
| `cost_usd`, `cost_source` | The sum, and `reported`, `estimated`, or `mixed`. When any call has no price they are null and `unknown`, and `usage` has the sum of the rest |
| `acceptance_pass`, `regression_pass`, `policy_pass`, `violation_count`, `grader_version` | null: the grader's |
| `retry_count` | Model calls started again, and stages run again as a retry |
| `approval_count` | The plan's approval, and each review, permission, and sign-in a person decided |
| `human_minutes` | null: Inkuna knows how long a run waited, not how long a person worked. The wait is `time.parts.waitingMs` |
| `patch_hash` | `patch.sha256` |
| `log_path` | null: the runner's |

A token field is null when any call did not report it, as Copilot does not report input. A call that ended early reports a floor. It is included, and `usage` counts such calls.

### Where it is read

- **`inkunactl run manifest [--patch FILE] RUN_ID`** prints the manifest as JSON, beside `inkunactl run events`. It opens the database read-only, so it works while the app is open. `--patch` also writes the patch.
- **`pkg/engine`:** `Manifest` returns the same document as a typed value and `Patch` writes the patch, on both `*Reader` and `*Local`. They are not added to the `Engine` interface, which holds what every engine must do.

The desktop app does not show it. That is a later issue, if anyone needs it.

### As built

What #241 settled that the text above leaves open:

- **A second run from the same plan has `planApprovalMs` null too.** The time since the plan was saved holds the first run, so counting it would add that run's time to the second. A rerun counts from when its own plan was made.
- **A call asked again after a sign-in is not a retry.** The start before it stopped before the model ran, and ADR-021 counts the two as one call.
- **A clock set back does not undo the log's order.** An event logged after another is never earlier than it in the split, so no part is below zero.

What #242 settled:

- **The hash also covers the remote advisors planning may use and how much of a check's log is kept,** which `inkuna.yaml` sets and which change what a run does. Of the shared stages, only those the rules use count, so an unrelated one on one machine changes nothing.
- **A secret a person wrote into a file is hidden too.** Before anything is hashed, the value of each declared secret is replaced wherever it appears, and so are the paths of the repository and the data directory. Only secrets Inkuna can read are known: one pasted in without being declared cannot be.
- **A runtime's program counts by its file's name,** not by where it is.
- **Inkuna's version is recorded with each configuration,** since a run can be continued by a later build than the one that started it.
- **An approved review records a configuration in the round it paused in,** so a round can have two. A run with nothing left to run records none.
- **Git runs in an empty repository of its own to write the patch.** Flags do not cover everything that changes a diff: a repository's configuration and `.gitattributes` in whichever checkout git runs in do too. The temporary repository only borrows the project's objects.
- **A binary file's change is compressed by git,** and git builds with a different zlib can write other bytes for it. The hash of a patch with one is therefore only sure to match on machines with the same git build. `patch.tree` always matches.

What #243 settled:

- **`usage` has the total, the run's own calls, and the planning calls,** each with sums over the calls that reported a figure and counts of those that did not. A call with no input at all is one whose runtime did not report it, since every prompt has tokens.
- **`limited` is a key of its own:** the limit the run stopped at.
- **`plan.revised` follows reruns.** A rerun runs the plan of the run it reruns, so an edit made for that one counts, when it was made before the rerun took the plan. A revision made after a run's approval is not that run's. It is null when the approval that started one of those runs was not recorded, or a run it reruns was deleted, unless what is left says it was edited.
- **`runtime_version` and `model_id` cover peers' calls too,** and not planning's, which the plan's own fields describe.
- **`approval_count` counts each approval of the plan,** so a run resumed in place under an approved rerun plan has two.
- **A run that committed nothing has no `patch.tree`.** Its files are its base's, and the manifest reads only the database.
- **A run that made no model call used and cost zero,** which is known, and has no `cost_source`.
- **`--patch` writes the patch before the manifest is printed,** so a manifest on stdout always has its patch.

## Consequences

- **A benchmark needs one command per run.** The runner fills in the null fields it owns, and grades the patch the manifest names.
- **Time can be checked.** The parts add up, and each comes from stored events, so a wrong split can be corrected for past runs by fixing the code that reads them.
- **The log gains two events each time a run waits for a slot.** Sinks receive them. A reader already accepts kinds it does not know.
- **A run start does more:** it reads the configuration's files and runs one version command per runtime.
- **The hash changes when its parts do.** Adding a part changes every later hash, so hashes compare only between runs of one Inkuna version. A benchmark pins the version anyway.
- **What later work must keep true, and where Go enforces it:**

| Rule | Enforced by |
| --- | --- |
| The parts add up to the total, for every order of events | A property test over generated event logs |
| Two workspaces at different paths with the same configuration have the same hash, and each covered setting changes it | Tests of the configuration hash |
| No secret value reaches the hash or the manifest | A test with a known secret in every place one can be declared |
| The patch hash does not depend on the person's git configuration, and the patch applied to the base gives the tree | Tests with a hostile git configuration, on all platforms |
| Every field of the run record is present | A golden manifest |

- **Revisit** when the scheduler gains locks and priorities (ADR-003), which may give a stage more than one reason to wait, or if a benchmark needs the configuration hash to compare across Inkuna versions.
