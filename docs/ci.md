---
title: Running Inkuna in CI
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [inkunactl, cli, ci, security]
status: current
---

# Running Inkuna in CI

`inkunactl workflow` runs Inkuna without the app, so a CI job can plan a task, run it, and act on the exit code. This guide has two GitHub Actions jobs: one that checks your setup on every pull request with a scripted runtime and no credentials, and one that runs a real provider with a protected key. [cli.md](cli.md) is the reference for the commands, their output, and their exit codes.

## What a job needs

- **`inkunactl`**, from a [release](#installing-a-release).
- **git**, with a name and an email to commit with. Inkuna commits each step that writes, and never pushes.
- **A data directory of its own.** `INKUNA_DATA_DIR` names it. Inkuna keeps `inkuna.yaml` and its database there.
- **The repository under `repositories`** in that `inkuna.yaml`, with an absolute path.
- **A runtime**: a provider's CLI with its key, or the script below.
- **The tools its checks use.** With no rules of its own, a repository gets the checks [its files call for](rules.md#detected-checks), such as `go test ./...`. One whose program is not installed fails the run.

Checks and agents run on the job's machine with the job's access, so use a runner that is thrown away afterwards, as GitHub's hosted ones are.

## Installing a release

The Linux download holds `inkunactl`, which needs only glibc 2.35 or later. The app beside it needs GTK, and the CLI does not. Keep the checksum of the version you chose in the workflow, not one downloaded with the file, so a changed download fails the job. Each release lists it in `SHA256SUMS`.

```yaml
- name: Install inkunactl
  env:
    INKUNA_VERSION: 0.4.0
    INKUNA_SHA256: c50a0a5662b7c33fa9ce12e930da7a8c0509e30701f31b6ac3185e2b21039800
  run: |
    name="inkuna-$INKUNA_VERSION-linux-amd64"
    cd "$RUNNER_TEMP"
    curl -fsSLO "https://github.com/inkuna-ai/inkuna/releases/download/v$INKUNA_VERSION/$name.tar.gz"
    echo "$INKUNA_SHA256  $name.tar.gz" | sha256sum --check
    tar -xzf "$name.tar.gz"
    echo "$RUNNER_TEMP/$name" >> "$GITHUB_PATH"
```

## With a scripted runtime

This needs no account, no key, and no network, so it is safe on every pull request, including those from forks. A short script stands in for the agent, declared as an [argument template](configuration.md#declaring-runtimes). The job makes a sample repository, plans a task, runs it to its review, and approves it. It shows that the installed version, the rules, and your handling of the output work together. It says nothing about what a model would do.

Save this as `ci/inkuna-sample.sh`. It also needs `jq`.

```bash
#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
export INKUNA_DATA_DIR="$work/data"
export GIT_AUTHOR_NAME=CI GIT_AUTHOR_EMAIL=ci@example.invalid
export GIT_COMMITTER_NAME=CI GIT_COMMITTER_EMAIL=ci@example.invalid
mkdir -p "$work/data" "$work/sample/.inkuna"

# The agent: it reads its prompt, changes a file when its step may write,
# and ends with the result every step answers with.
cat > "$work/agent" <<'AGENT'
#!/bin/sh
if [ "$1" = --version ]; then echo "scripted 1.0"; exit 0; fi
cat > /dev/null
if [ "$1" = write ]; then echo "a change" > change.txt; fi
echo '{"version":1,"status":"completed","summary":"Scripted","changes":[],"verification":[],"decisions":[],"risks":[]}'
AGENT
chmod +x "$work/agent"

cat > "$INKUNA_DATA_DIR/inkuna.yaml" <<YAML
version: 1
orchestrator:
  disabled: true
runtimes:
  scripted:
    binary: $work/agent
    readOnlyArgs: [read]
    writeArgs: [write]
    stdin: prompt
    output: text
repositories:
  - name: sample
    path: $work/sample
    defaultRuntime: scripted
YAML

cat > "$work/sample/.inkuna/rules.yaml" <<'YAML'
version: 1
default:
  stages:
    - id: implement
      kind: agent
      agent: implementer
      permission: worktree-write
    - id: verify
      kind: evaluation
      commands: [[git, diff, --check, HEAD~1]]
      dependsOn: [implement]
    - id: approval
      kind: approval
      review: true
      dependsOn: [verify]
YAML
cd "$work/sample"
git init --quiet --initial-branch=main
git add .
git commit --quiet --message "Sample"

# Plan, then run exactly the plan that was printed.
plan=$(inkunactl workflow plan --json "Add a file")
id=$(jq -r .result.id <<< "$plan")
digest=$(jq -r .result.digest <<< "$plan")

# The run stops at its review, which is exit code 4.
code=0
run=$(inkunactl workflow run --json --non-interactive --plan "$id" --digest "$digest") || code=$?
if [ "$code" -ne 4 ]; then
  echo "the run exited $code, not 4: $run" >&2
  exit 1
fi
branch=$(jq -r .result.branch <<< "$run")
git show "$branch:change.txt"

# Only a sample is approved by a script. See "Reviews" below.
inkunactl workflow approve --json --run "$(jq -r .result.id <<< "$run")" \
  --decision "$(jq -r '.pending[0].id' <<< "$run")" \
  --stage "$(jq -r '.pending[0].stage' <<< "$run")" \
  --round "$(jq -r '.pending[0].round' <<< "$run")" --approve |
  jq -e '.result.state == "completed"'
```

The workflow that runs it:

```yaml
name: Inkuna sample
on:
  pull_request:
permissions:
  contents: read
jobs:
  sample:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      # The "Install inkunactl" step from above goes here.
      - run: bash ci/inkuna-sample.sh
```

## With a real provider

This job runs a task on your repository with Claude Code and keeps the change for a person to review. Someone with write access starts it from the Actions tab.

```yaml
name: Inkuna task
on:
  workflow_dispatch:
    inputs:
      objective:
        description: What to do
        required: true
permissions:
  contents: read
jobs:
  task:
    runs-on: ubuntu-24.04
    environment: inkuna
    timeout-minutes: 60
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      # The "Install inkunactl" step from above goes here, and the steps that
      # install what your checks need, such as actions/setup-go.
      - run: npm install --global @anthropic-ai/claude-code
      - name: Configure Inkuna
        run: |
          mkdir -p "$RUNNER_TEMP/inkuna"
          cat > "$RUNNER_TEMP/inkuna/inkuna.yaml" <<YAML
          version: 1
          orchestrator:
            disabled: true
          runtimes:
            claude:
              secrets: [ANTHROPIC_API_KEY]
          secrets:
            - name: ANTHROPIC_API_KEY
          limits:
            run:
              cost: 5.00
          repositories:
            - name: project
              path: $GITHUB_WORKSPACE
              defaultRuntime: claude
          YAML
      - name: Run the task
        env:
          ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
          INKUNA_DATA_DIR: ${{ runner.temp }}/inkuna
          OBJECTIVE: ${{ inputs.objective }}
          GIT_AUTHOR_NAME: Inkuna
          GIT_AUTHOR_EMAIL: inkuna@example.invalid
          GIT_COMMITTER_NAME: Inkuna
          GIT_COMMITTER_EMAIL: inkuna@example.invalid
        run: |
          mkdir -p "$RUNNER_TEMP/out"
          plan=$(inkunactl workflow plan --json -- "$OBJECTIVE")
          code=0
          inkunactl workflow run --json --non-interactive \
            --plan "$(jq -r .result.id <<< "$plan")" \
            --digest "$(jq -r .result.digest <<< "$plan")" > "$RUNNER_TEMP/out/run.json" || code=$?
          branch=$(jq -r '.result.branch // empty' "$RUNNER_TEMP/out/run.json")
          if [ -n "$branch" ] && git rev-parse --quiet --verify "refs/heads/$branch" > /dev/null; then
            git diff --binary "HEAD...$branch" > "$RUNNER_TEMP/out/change.patch"
          fi
          run=$(jq -r '.result.id // empty' "$RUNNER_TEMP/out/run.json")
          if [ -n "$run" ]; then
            inkunactl diff --out "$RUNNER_TEMP/out/run.html" "$run"
          fi
          # Finished, or waiting for its review: either way there is a change to read.
          if [ "$code" -ne 0 ] && [ "$code" -ne 4 ]; then exit "$code"; fi
      - uses: actions/upload-artifact@v7
        if: ${{ !cancelled() }}
        with:
          name: inkuna
          path: ${{ runner.temp }}/out/
```

The job keeps three files: `run.json`, what the command printed; `change.patch`, for `git apply`; and `run.html`, a page with the change, its commits, and the log of each failed check. When a run fails, `run.json` says only that it did, so read the page for why.

Starting the run writes the branching settings its plan proposes to `.inkuna/branching.yaml` in the checkout when the repository has none. Commit one to choose them yourself ([branching.md](branching.md)).

### Protecting the key

- **Keep it in an environment.** Create an environment named `inkuna`, add `ANTHROPIC_API_KEY` to it as an environment secret rather than a repository secret, require a reviewer, and allow only the default branch to deploy to it. A workflow changed on another branch then cannot read the key.
- **Never give it to a pull request.** GitHub gives no secrets to `pull_request` workflows from forks. Do not get around that with `pull_request_target` and a checkout of the pull request: its `.inkuna/rules.yaml` names commands that run on the machine, and its files reach the agent's prompt.
- **Set it on the one step that needs it,** as above, not on the job.
- **Pass text in through `env`,** as `OBJECTIVE` is. Written into `run:` as an expression, an objective could hold shell commands.
- **Use a key of its own,** with a spending limit at the provider. `limits.run.cost` stops a run by its [estimated cost](budgets.md), which is not the provider's bill.
- **Pin actions and CLIs** in a job that holds a key: an action to its commit, and the npm package to a version.

Inkuna gives a worker the declared secrets that its runtime lists in `inkuna.yaml`, and those its agent lists under [`secrets`](agents.md#file-format). An agent can come from the repository, so a file in `.inkuna/agents/` can ask for any secret `inkuna.yaml` declares, on whatever runtime its steps use. It cannot get one that is not declared, so declare only what the job needs.

A worker can read the secrets it is given, so what it may run matters: review `.inkuna/`, both rules and agents, as you review code. Inkuna replaces their values in what the CLI prints ([Secret redaction](cli.md#secret-redaction)).

## What to do with each exit code

| Code | Means | In a job |
| --- | --- | --- |
| `0` | The command succeeded, and a run it followed completed. | Go on. |
| `1` | The run or the command failed. | Fail. `error.message` and stderr say what failed, and `inkunactl diff` shows the checks' logs. |
| `2` | The request was refused: bad flags, an answer that matches nothing, a changed plan, or a policy. | Fail. Trying again gives the same answer. |
| `3` | The run was cancelled, as when the job is stopped. | Fail. |
| `4` | A plan or a review waits for a person. | Not a failure and not a success: keep the change for review. |
| `5` | A step asked something nobody had answered, so the run stopped. | Fail, and add the answer to an [`--answers` file](cli.md#mid-step-decision-answers---answers-file). |
| `6` | A [time limit](cli.md#time-limits) you set was up. | Fail. |

A step under `bash -e`, which is GitHub's default, ends at the first code that is not `0`. Catch it with `|| code=$?`, as both examples do. Read stdout only as the one JSON envelope, and let stderr go to the log.

## Reviews

A run that stops at a review can be approved only where its data directory, its repository, and its worktree still are, at the same paths. A hosted runner is deleted with all three, so `workflow approve` in a later job finds no run. There are three ways to work with that:

- **Review the change, not the run.** Keep the patch, as the job above does, and review it as a pull request. The run stays unfinished and is thrown away. Any stages after the review do not run.
- **End the rule without a review.** A last `approval` stage without `review: true` is approved with the plan, so the run finishes with exit code `0`. The change still goes nowhere by itself, because Inkuna does not push.
- **Use your own runner** that keeps its disk, and approve there with the command stderr prints. Give it only trusted work.

Do not have a job approve the review of its own run, except on a sample: nobody would have read the change. That is also why an `--answers` file cannot hold a review.
