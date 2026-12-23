---
title: Staffing with Jev
lastUpdated: 2026-12-23
author: Brandon Manning
tags: [planning, orchestrator, jev, design]
status: current
---

# Staffing with Jev

This note is the result of the spike in [#25](https://github.com/inkuna-ai/inkuna/issues/25), and the reference for what [#26](https://github.com/inkuna-ai/inkuna/issues/26) built from it: `internal/orchestrator/jev.go` asks the questions, and `planner.staff` runs the cascade. [agents.md](agents.md#jev-staffs-first) describes planning with Jev for someone using Inkuna, and [configuration.md](configuration.md) its settings.

Jev is TypeSafe's judgment model. It answers typed questions about a JSON state with numbers: which option, what score, how likely a statement is true. Each answer comes with a confidence. Inkuna's Go client for it is `internal/typesafe` ([configuration.md](configuration.md#secrets) covers the key). This note asks whether Jev can do the orchestrator's job for `auto` stages: choose the agent, score the stage from 1 to 10, and choose its skills. It measures Jev against hand labels, the LLM orchestrator, and `orchestrator.Fallback`.

**The answer is yes.** On 21 tasks planned from this repository's own rules, Jev picked the labelled agent for every stage with a real choice, in every repeat. The LLM orchestrator missed one, and the fallback missed seven of 18. Jev's scores are as close to the labels as the LLM's, about one point. A plan costs about $0.00006 and 0.1 s, where the LLM call costs about $0.036 and 7 s. So planning asks Jev first, and only the stages it is unsure about go to the LLM.

## Decisions

| Question | Decision | Why, in one line |
|---|---|---|
| State shape | One request per plan | Same agent picks as one request per stage, closer scores (0.94 against 1.10 from the label), and one request instead of one per stage. |
| Agent question | A `choice` among the agents Go would accept, each option the agent's description, kinds, skills and tags. No question when only one agent is eligible | Every eligible pick matched the label. |
| Complexity question | A 10-level `score` with the rubric below. The step score is `round(level) + 1` from Jev's mean level | The mean is closer to the label than the most probable level (0.94 against 1.14). |
| Skills | One `noul` per skill offered beyond the stage's required ones. Give the skill when the noul is 0.7 or more | At 0.7 every stage's whole set matched the label. Keeping the agent's declared skills changed nothing. |
| Agent floor | 0.7: a stage whose agent answer is under it goes to the LLM orchestrator | It sends about 1 choice in 8 to the LLM, including the one stage the LLM and the label disagree about. |
| Complexity floor | None: Jev's score stands, whatever its confidence | Score confidence does not predict score error (see [Confidence floor](#confidence-floor)). |
| LLM fails on an escalated stage | Jev's pick wins over `orchestrator.Fallback` | On escalated stages Jev was right every time and the fallback at most a third of the time. |

## How the questions are asked

The state is what the LLM orchestrator gets, less what Jev doesn't need. That means the task brief, the repository brief, and the plan's agent stages, each with its id, title, permission, required skills, the agent a rule named, and the titles of the stages it comes after. The routing table and the orchestrator's instructions are left out. The rubric in the score question takes their place, and TypeSafe warns that text irrelevant to a question lowers accuracy.

```json
{
  "repository": {"languages": ["Go", "TypeScript/JavaScript"], "manifests": ["Taskfile.yml", "go.mod", "..."]},
  "stages": [
    {"id": "reproduce", "title": "Reproduce and locate the defect", "permission": "read-only", "agent": "researcher", "requiredSkills": ["conventions"]},
    {"id": "fix", "title": "Implement the fix", "permission": "worktree-write", "requiredSkills": ["conventions"], "after": ["Reproduce and locate the defect"]}
  ],
  "task": {"kind": "bugfix", "title": "Diff view jumps to the top on a new commit", "objective": "..."}
}
```

The fields go in this order, the one measured: with the task first, one pick changed (see [Limits](#limits)).

Each stage gets its own questions, which name their stage in structured instructions:

- **`<stage>/agent`**, a `choice`, for an `auto` stage with more than one eligible agent. Go offers only the agents `orchestrator.Validate` would accept: a writable stage gets only writable agents, and a remote agent is offered only when it is marked `auto`. Each option's description is an object holding the agent's `description`, `specializesIn` (its task kinds, or "general-purpose"), `skills`, `tags`, and, for a remote agent, `runs`, which says it runs off this machine and sees only what the stage sends it. The instructions ask "Which agent should do this stage of the task?". They also ask Jev to consider the stage's own work and to prefer a specialist.
- **`<stage>/score`**, a `score`, for every agent stage. It asks "How hard is this stage's own work?", with a note that a stage that only profiles, summarizes, or writes a short note is easy even in a large task.
- **`<stage>/skill/<id>`**, a `noul`, for each skill offered beyond the stage's required ones on an `auto` stage. It states that the agent doing the stage needs the skill, with the skill's id and description. `true` means the stage's work touches what the skill covers.

The rubric has ten levels. Jev counts them from 0 and returns the probability-weighted mean, so level *n* is step score *n* + 1. The bands match the LLM orchestrator's instructions: 1 to 3 narrow, 4 to 7 ordinary, 8 to 10 hard.

| Level | Step score | Meaning |
|---|---|---|
| 0 | 1 | Mechanical: a lookup, a rename, or a one-line change. |
| 1 | 2 | Narrow: a short doc change, or a one-file edit that follows an existing pattern. |
| 2 | 3 | Small: a few related edits in one place, or a short summary of work already done. |
| 3 | 4 | Ordinary and small: a feature or fix in a few files with an obvious approach, or a review of a small diff. |
| 4 | 5 | Ordinary: a feature or fix across a few files, a review of a moderate diff, or research that traces one code path. |
| 5 | 6 | Ordinary but harder: the cause is unknown, or the tests must be designed. |
| 6 | 7 | Demanding: changes across packages with compatibility to keep, or a large review. |
| 7 | 8 | Hard: cross-cutting or architectural, security-sensitive, concurrent, or a data migration. |
| 8 | 9 | Very hard: a defect or a design that spans subsystems, where mistakes are costly. |
| 9 | 10 | Open design where a wrong answer is costly. |

The questions are built by `orchestrator.JevRequest` in `internal/orchestrator/jev.go`. The eval asks with it, so rerunning the eval measures what planning sends. The per-stage shape, which planning doesn't use, stays in the spike's `jev_questions_test.go`.

## How planning uses it

```mermaid
flowchart TD
    plan[Planner: agent stages] --> jev[Jev: one request per plan]
    jev -->|agent confidence at or over 0.7| keep[Jev's agent, score and skills]
    jev -->|agent confidence under 0.7, or Go rejects the answer| llm[LLM orchestrator: the escalated stages]
    jev -->|no key, or Jev fails| llmAll[LLM orchestrator: every stage, as today]
    llm -->|valid decision| merged[Escalated stages take the LLM's answers]
    llm -->|fails or rejected| jevPick[Jev's pick stands, or the fallback without one]
    keep --> validate[orchestrator.Validate]
    merged --> validate
    jevPick --> validate
    llmAll --> validate
    validate -->|rejected| fallback[orchestrator.Fallback]
```

Go validates every decision, whoever made it: each Jev answer stage by stage, then the merged decision. With no key, or when TypeSafe fails, planning works as it did before Jev. The plan notes say how many stages each step staffed and why each escalated stage went on. The record of each step will say who staffed it ([#28](https://github.com/inkuna-ai/inkuna/issues/28)).

## Measurements

From `INKUNA_JEV_LIVE=1 go test ./internal/orchestrator -run TestJevEval` on 2026-12-04, asking with the production request, against `jev-1.14.0` with three repeats of each shape. The spike's runs on 2026-12-03, with the same request, gave the same agent picks. The LLM orchestrator is Claude Code as planning runs it: no tools, an empty directory, and the built-in instructions. It ran on its default model, `claude-opus-5-5`, at `high` effort, recorded once in `testdata/jev/llm-claude.json`.

### The fixtures

The fixtures are 21 tasks in `internal/orchestrator/testdata/jev/`. Each is the staffing request the planner builds from this repository's `.inkuna/` rules, agents and skills, with a hand label for every agent stage. Together they have 28 agent stages, 18 of which have a real choice of agent. The set covers every task kind, read-only and writable `auto` stages, rule-named stages Jev only scores, and two remote advisors: `threat-modeler`, marked `auto`, and `license-auditor`, which only a rule may use. `TestJevFixtures` checks in `task ci` that every label is a decision `orchestrator.Validate` accepts.

The labels were written before any model answered, and need review: see [Limits](#limits).

### Agent choice

| Staffed by | Matches the label | Agrees with the LLM | Right where the fallback is wrong | Wrong where the fallback is right |
|---|---|---|---|---|
| Jev, per plan | 54/54 (100%) | 51/54 (94%) | 21 | 0 |
| Jev, per stage | 54/54 (100%) | 51/54 (94%) | 21 | 0 |
| LLM orchestrator | 17/18 (94%) | – | 6 | 0 |
| `orchestrator.Fallback` | 11/18 (61%) | – | – | – |

Jev's counts cover all three repeats. The fallback takes the first specialist by name, so it gives every writable implementation stage to `implementer` and every review to `reviewer`. That misses the UI, migration, and test work, the security review, and the threat model.

The only disagreement is `research-remote-threats`. The label and Jev give it to the remote `threat-modeler`. Claude gave it to `researcher`, reasoning that the stage needs to read Inkuna's code and that sending its design to an outside advisor is itself a risk. That is a fair reading. Jev's confidence there, 0.48, was its lowest on any stage, so the floor sends exactly this kind of stage to the LLM.

### Complexity

| Scored by | Mean distance from the label | Within 1 | Mean distance using the most probable level | Mean distance from the LLM | Stages whose score moved between repeats |
|---|---|---|---|---|---|
| Jev, per plan | 0.94 | 68/84 (81%) | 1.14 | 0.80 | 3/28 |
| Jev, per stage | 1.10 | 64/84 (76%) | 1.32 | 0.88 | 1/28 |
| LLM orchestrator | 0.93 | 23/28 (82%) | – | – | – |
| `orchestrator.AssessStage` | 1.96 | 13/28 (46%) | – | – | – |

Jev scores as well as the LLM and about twice as well as the deterministic score. It is closer to the LLM than either is to the labels. Both models score narrow work 1 to 2 points above the label, for example a one-flag CLI change at 4 against a label of 2. That suggests the labels at the low end are strict as much as the models are generous. Jev also scores the hardest stages a point or two low. It rated the symlink sandbox escape 6 against a label of 8, a stage the LLM scored 8. Over four full runs with this request, the per-plan mean distance was 0.93 to 0.94, and a stage's score moved by at most one point between repeats.

### Skills

The only skills offered beyond a stage's required ones are `wails-frontend` and `sqlite-migrations`, on the 12 writable `auto` stages of implementation and bugfix tasks.

| Shape | Threshold | Whole set matches the label | Extras given that the label has | Extras the label has that were given |
|---|---|---|---|---|
| Per plan | 0.5 | 33/36 (92%) | 15/18 (83%) | 15/15 (100%) |
| Per plan | 0.7 | 36/36 (100%) | 15/15 (100%) | 15/15 (100%) |
| Per stage | 0.5 | 35/36 (97%) | 15/16 (94%) | 15/15 (100%) |
| Per stage | 0.7 | 36/36 (100%) | 15/15 (100%) | 15/15 (100%) |

Asking about every extra and keeping the chosen agent's declared skills gave identical results, because Jev rated each agent's declared skill high whenever the label wanted it. Asking about every extra is the simpler rule: it doesn't depend on the agent answer in the same request. The LLM orchestrator's whole set matched the label on 10 of 12 stages.

This repository offers few skills, so the skill result says less than the others. A repository with many overlapping skills is where the threshold will matter.

### Confidence floor

Agent answers, one request per plan:

| Agent floor | Escalated | Wrong among the rest | Jev right among the escalated | Fallback right among the escalated |
|---|---|---|---|---|
| 0.5 | 3/54 (6%) | 0/51 | 3/3 | 0/3 |
| 0.6 | 3/54 (6%) | 0/51 | 3/3 | 0/3 |
| 0.7 | 7/54 (13%) | 0/47 | 7/7 | 2/7 |
| 0.8 | 9/54 (17%) | 0/45 | 9/9 | 3/9 |

The median agent confidence was 0.93, and the 10th percentile 0.69. Jev made no wrong pick, so the floor can't be chosen from the trade against wrong picks that #25 asked for. It is chosen instead by how much it sends to the LLM: 0.7 sends about one choice in eight. That is the contested threat-model stage in every repeat, plus streaming artifacts and the Settings switch with its binding, in two repeats each. Those two sit at 0.68 to 0.73, right at the floor, so whether they escalate varies from run to run: the spike's run escalated each once.

Complexity answers, same runs:

| Score floor | Escalated | More than 1 off among the rest |
|---|---|---|
| 0.3 | 9/84 (11%) | 13/75 (17%) |
| 0.5 | 24/84 (29%) | 10/60 (17%) |
| 0.7 | 44/84 (52%) | 5/40 (12%) |

Raising the floor sends many more stages to the LLM without making the confident scores much better. The LLM's scores are no closer to the labels than Jev's anyway. So a score never escalates a stage. A stage escalated for its agent takes the LLM's score with it.

### Cost and latency

| Staffed by | Requests per plan | Input tokens | Output tokens | Cost per plan | Mean time | 90th percentile |
|---|---|---|---|---|---|---|
| Jev, per plan | 1.0 | 1,362 | 0 | $0.000057 | 0.10 s | 0.12 s |
| Jev, per stage | 1.3 | 1,466 | 0 | $0.000062 | 0.12 s | 0.19 s |
| LLM orchestrator | 1 | 5,018 | 609 | $0.0356 | 6.83 s | 8.90 s |

Jev is priced at $0.042 per million input tokens, with output free. TypeSafe publishes no pricing page, so that figure comes from its launch materials as third parties report them ([eesel.ai](https://www.eesel.ai/blog/typesafe-jev-pricing), [flaviocopes.com](https://flaviocopes.com/jev-pricing/)). The LLM's cost is the one Claude Code reports, which is what the call would cost through the API; on a subscription it uses quota instead. Its calls ran three at a time, which may add to the times.

On these plans Jev is about 600 times cheaper and 70 times faster than the LLM call it replaces. A plan that escalates one stage still pays for an LLM call, so the saving comes from the plans that don't escalate: 56 of 63 here (89%).

The client's byte budgets assume two bytes per token ([#24](https://github.com/inkuna-ai/inkuna/issues/24)). Measured, Jev bills one token per 2.7 bytes of state and questions on average, and never fewer than 2.2. The budgets are on the safe side, as intended.

## Limits

- **The labels are one person's.** They were written before any model answered, and the reviewer should check the contested ones: `research-remote-threats` (remote advisor or researcher) and the low scores on narrow stages.
- **The set is small and from one repository.** It has 21 tasks, 18 choices of agent, Inkuna's own agents, and few skills. Jev made no wrong agent pick, so the error rate at a floor is unmeasured. It is bounded by what a set this size can show.
- **Jev is sensitive to how the state is laid out.** The production request first put the task ahead of the repository and the stages. That changed one pick: Jev gave the contested threat-model stage to `researcher` at 0.46, agreeing with the LLM rather than the label, in every repeat. The other picks, the scores and the skills held. The request keeps the order measured here, and a change to the state should be measured again before it ships.
- **Repeats agree, but not exactly.** The agent picks were identical in every run. Scores moved by a point on about one stage in ten, and the per-plan figures vary in the second decimal between runs. The eval reproduces the agent results exactly and the score results to within about 0.05.

## Rerunning the eval

```sh
# The LLM orchestrator's staffing, once; the eval then reads the record.
INKUNA_JEV_LLM=claude go test ./internal/orchestrator -run TestJevRecordLLM -timeout 60m
# Jev, against TYPESAFE_API_KEY from the environment or the keychain.
INKUNA_JEV_LIVE=1 go test ./internal/orchestrator -run TestJevEval -timeout 30m
```

`task test:provider:jev` runs the second, as does `task test:provider`. So does the Provider tests workflow (`.github/workflows/provider-tests.yml`), started from the Actions tab, with the `TYPESAFE_API_KEY` repository secret; it keeps the report with the run.

The eval writes its report to `.inkuna/out/jev-eval.md` and every answer to `.inkuna/out/jev-answers.json`. `INKUNA_JEV_REPEATS` sets the repeats (3), `INKUNA_JEV_MODEL` the model (`jev-1.14.0`), and `INKUNA_JEV_LLM_MODEL` and `INKUNA_JEV_LLM_EFFORT` the LLM's model and effort. `INKUNA_JEV_FIXTURES=write go test ./internal/orchestrator -run TestJevWriteFixtures` replans the fixtures after a change to `.inkuna/` and keeps their labels. None of these runs in `task ci`. There, `TestJevFixtures` and `TestJevQuestionsOffline` check the labels and every question against a fake server, with no key.
