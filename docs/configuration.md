---
title: Configuration
lastUpdated: 2027-01-01
author: Brandon Manning
tags: [config]
status: current
---

# Configuration

Inkuna reads its configuration in three layers. Built-in defaults come first, `inkuna.yaml` overrides them, and environment variables override the file. Secret values never live in the file; the file only declares which named secrets Inkuna should resolve.

## Where inkuna.yaml lives

- `$INKUNA_CONFIG` if set, otherwise
- `<data dir>/inkuna.yaml`, where the data dir is `$INKUNA_DATA_DIR` or the OS user config directory plus `Inkuna` (for example `~/Library/Application Support/Inkuna` on macOS).

The file is written with owner-only permissions (0600). Unknown keys are rejected on load so credentials or typos never silently pass through, and the file must hold a single YAML document.

### Custom data directories

When the setup wizard, or a save of `dataDir` in Settings, chooses a directory other than the default, it also writes a locator `inkuna.yaml` at the default location whose `dataDir` names the chosen directory. `config.Load` follows that pointer when neither `INKUNA_DATA_DIR` nor `INKUNA_CONFIG` is set, so the configuration is found on the next launch without any environment setup. Setting either variable bypasses the locator.

Saving a different `dataDir` in Settings follows the same layout: the configuration is written into the new directory, the locator is pointed at it, and clearing the field puts the configuration back at the default location. A directory that already has its own `inkuna.yaml` is refused before anything is written, because startup would read that file and the settings being saved would not apply; remove the file, or start Inkuna with `INKUNA_DATA_DIR` to use that directory as it is. Further saves before the restart keep the copy in the new directory current. The running app keeps the directory it has open and reports that a restart is needed; the database, artifacts, and worktrees are not moved. With `INKUNA_DATA_DIR` or `INKUNA_CONFIG` set, the field is shown as overridden and a save leaves the locator alone.

## inkuna.yaml reference

```yaml
version: 1
dataDir: ""                      # optional override of the data directory
orchestrator:
  runtime: claude                # codex | claude | copilot | antigravity | grok; left out = automatic
  model: ""                      # explicit model; blank uses the routing policy
  reasoningEffort: ""            # low | medium | high | xhigh (runtime-specific)
  maxTurns: 0                    # 0 or absent = unlimited within the planning timeout
  readTools: false               # true = staffing may read the repository with read-only tools
  disabled: false                # true = deterministic staffing only, without Jev too
  jev:                           # Jev staffs first when TYPESAFE_API_KEY resolves
    disabled: false              # true = never ask Jev
    model: ""                    # blank = jev-1.14.0
    minConfidence: 0.7           # 0 to 1; a stage Jev is less sure of goes to the orchestrator
runtimes:
  codex:
    binary: codex
    secrets: []                  # secret names exported to codex workers
  claude:
    binary: claude
    secrets: []
    userConfig: false            # true = workers load your own CLI setup (hooks, skills, memory, plugins)
    userMcp: []                  # your own MCP servers, as `claude mcp list` names them, for every step
  copilot:
    binary: copilot
    secrets: []
  antigravity:
    binary: agy
    secrets: []
  grok:
    binary: grok
    secrets: []
  claude-work:                   # another copy of a built-in CLI
    preset: claude
    binary: /opt/claude-work/bin/claude
  gemini:                        # a CLI described by an argument template
    label: Gemini CLI
    binary: gemini
    stdin: none                  # prompt | none
    output: text                 # claude-stream-json | codex-json | copilot-json | antigravity-stream-json | grok-streaming-json | text
    args: ["--prompt", "{prompt}", "--model", "{model}"]
    readOnlyArgs: ["--approval-mode", "plan"]
    writeArgs: []                # empty = this runtime only runs read-only steps
    versionArgs: ["--version"]
    secrets: []
concurrency:
  maxTasks: 3                    # concurrently executing workflows
  maxWorkers: 2                  # concurrent steps inside one workflow
timeouts:                        # Go durations
  planning: 5m
  worker: 30m
  verifier: 15m
  approval: 15m
  health: 3s
  auth: 5m
  linear: 15s
notifications:
  desktop: true
secrets:
  - name: LINEAR_API_KEY
    description: Linear personal API key
    required: false
repositories:
  - name: inkuna
    path: /absolute/path/to/repository
    defaultRuntime: claude
    rules: ""                    # optional rules file, relative to the repository or absolute; default .inkuna/rules.yaml
    docs: ""                     # optional docs root, relative to the repository and inside it; default docs
    tracker:                     # optional; lowers what .inkuna/tracker.yaml allows, on this machine only
      writes: [comment]          # keep only these kinds; [] allows none; absent keeps the repository's
      updates: { start: false }  # false turns an update off; absent keeps the repository's
    limits:                      # optional; this project's run limits, key by key in place of limits.run
      run: { cost: 5.00 }
agents:
  directories: []                # global agent directories; default <data dir>/agents
stages:
  directories: []                # global stage library directories; default <data dir>/stages
linear:
  endpoint: https://api.linear.app/graphql
github:
  host: github.com
  protocol: https                # https | ssh
  binary: gh
routing:                         # optional; omit to keep the built-in bands
  bands:
    claude:                      # replaces the built-in bands for this runtime only
      - { minimum: 1, maximum: 6, model: sonnet, reasoningEffort: low }
      - { minimum: 7, maximum: 10, model: opus }
remoteAgents:                    # optional; written by the Agents view
  - name: security-advisor
    cardUrl: https://advisor.example.com/.well-known/agent-card.json
    enabled: true
    secret: ADVISOR_TOKEN        # a name from secrets:
    auto: false
    sendArtifacts: false
    pinned: { digest: "sha256:…", url: https://advisor.example.com/a2a, protocolVersion: "0.3.0", auth: bearer }
approvals:                       # optional
  starters: []                   # principal IDs that may start a plan someone else approved
mcpServers:                      # optional; MCP servers a rule stage or an agent can grant its steps
  - name: docs-search
    description: Searches the team's design archive
    command: [npx, -y, "@example/docs-mcp@2.1.0"]   # argv, never a shell
    env:
      DOCS_TOKEN: DOCS_TOKEN     # the server's variable: a name from secrets:
    tools: [search, read_page]   # optional; the tools a worker may call, default all
  - name: linear
    url: https://mcp.linear.app/mcp
    bearer: LINEAR_API_KEY       # a name from secrets:, sent as the bearer token
    tracker: linear              # a tracker's own server: tools required, read tools only
    tools: [get_issue, list_issues, list_comments]
checks:
  logBytes: 1048576              # optional; bytes of each evaluation command's log kept
limits:                          # optional; each absent = no limit
  run:
    activeTime: 4h               # a run's working time, without waits for a person
    calls: 400                   # model calls started for a run
    cost: 20.00                  # US dollars a run's reported and estimated cost may reach
budgets:                         # optional; bytes of text a worker's context envelope may carry
  objective: 16384
  stagePrompt: 8192              # the prompt of the step's stage in the rules
  acceptanceCriteria: 8192       # in all
  constraints: 8192              # in all; the limits the user set on the task
  dependencySummary: 4096        # each
  decisions: 8192                # in all
  risks: 8192                    # in all
  skill: 12288                   # each
  humanResponses: 8192           # in all
  peerMessages: 16384            # in all
  previousTurn: 8192             # a turn that cannot resume its session gets the last turn's summary
  feedback: 16384                # in all; what a feedback round sends its target, every item kept
  previousRound: 8192            # a round that cannot resume its target's session gets its last run's summary
  envelope: 98304                # the whole envelope
pricing:                         # optional; adds to or replaces the built-in model prices
  models:
    gpt-5.6-sol:                 # US dollars per million tokens
      input: 4.5
      cacheWrite: 5.625          # the shorter cache lifetime; default input
      longCacheWrite: 11.25      # the longer one; default cacheWrite
      cacheRead: 0.45            # default input
      output: 27
  premiumRequest: 0.04           # US dollars per Copilot premium request
extensions:                      # optional; one section per extension an embedding binary builds in
  example:                       # the extension's name; the extension decodes the rest
    endpoint: https://records.example.com/inkuna
outbox:                          # optional; bounds what is kept for an embedding binary's sinks
  maxBacklog: 100000             # undelivered records per sink before the oldest become dead letters
  maxDeadLetters: 100000         # dead letters per sink before the oldest are discarded
  deadLetterAfter: 24h           # how long a sink may refuse one record before it is set aside
  keepDelivered: 720h            # how long a record every sink has taken stays (30 days)
  keepDeadLetters: 2160h         # how long a dead letter stays (90 days)
  sinks:
    example/audit:
      kinds: [approval, config.save]  # the only kinds this audit sink receives
    example/events:
      kinds: [run.finished, stage.usage]  # the only run event kinds this event sink receives
```

| Field | Default | Notes |
| --- | --- | --- |
| `version` | `1` | Must be `1`. |
| `dataDir` | empty | Used only when `INKUNA_DATA_DIR` and `INKUNA_CONFIG` are unset. |
| `orchestrator.runtime` | automatic | Which headless CLI plans and staffs `auto` stages. Left out, each project is planned on its own default runtime, and a new project's is a CLI that is signed in ([The default runtime](#the-default-runtime)). |
| `orchestrator.model` | empty | Pins the orchestrator model; otherwise the routing policy band applies. A model belongs to one CLI, so it is used only when `orchestrator.runtime` or its variable is set. |
| `orchestrator.reasoningEffort` | empty | Passed to the runtime when set. |
| `orchestrator.maxTurns` | unlimited | Model turn budget for the planning call; `0` or absent leaves it to the planning timeout. |
| `orchestrator.readTools` | `false` | Lets the staffing call read the repository: it runs in the repository with read-only tools, and every plan calls it, since its decision depends on files and is never reused. Without it the call has no tools and runs in an empty directory under the data directory ([agents.md](agents.md#how-the-orchestrator-chooses)). |
| `orchestrator.disabled` | `false` | Skip the model and staff stages deterministically. Turns Jev off too. |
| `orchestrator.jev.disabled` | `false` | Never ask Jev, TypeSafe's judgment model, even with a key. Without a key Jev never runs anyway. Settings → Orchestrator's **Use Jev when a TypeSafe key is available** checkbox sets it ([agents.md](agents.md#jev-staffs-first)). |
| `orchestrator.jev.model` | `jev-1.14.0` | The Jev model asked. The default is a pinned version, not the moving `jev-latest`, so staffing doesn't change when TypeSafe releases a model. |
| `orchestrator.jev.minConfidence` | `0.7` | Between 0 and 1. A stage whose agent answer is less sure than this goes to the orchestrator; `0` sends none. [jev.md](jev.md#confidence-floor) explains the default. |
| `runtimes.<name>.binary` | `codex`, `claude`, `copilot`, `agy`, `grok` | Executable name or absolute path. Required for a template. |
| `runtimes.<name>.secrets` | empty | Secret names exported into that runtime's worker processes. Each name must appear in `secrets`. |
| `runtimes.<name>.label` | the name | Shown in the app. |
| `runtimes.<name>.preset` | | `codex`, `claude`, `copilot`, `antigravity`, or `grok`: run this entry through that built-in adapter. See [Declaring runtimes](#declaring-runtimes). |
| `runtimes.<name>.userConfig` | `false` | Built-in adapters only: workers load the user's own CLI setup instead of starting without it. See [What a worker's CLI loads](#what-a-workers-cli-loads). Refused on a template, `antigravity`, and `grok`. |
| `runtimes.<name>.userMcp` | empty | Built-in adapters only: the user's own MCP servers, by the names the CLI lists them under, that every step on this runtime is given with all their tools. See [Your own MCP servers](#your-own-mcp-servers). Refused on a template, `antigravity`, `grok`, twice in one list, or under a name `mcpServers` declares. |
| `runtimes.<name>.args`, `readOnlyArgs`, `writeArgs`, `stdin`, `output`, `versionArgs` | | The argument template of a runtime without a preset. |
| `concurrency.maxTasks` | `3` | Runs beyond this wait in the `queued` state. |
| `concurrency.maxWorkers` | `2` | Parallel steps within a run (also capped at 2 by the scheduler). |
| `timeouts.*` | see above | Positive Go durations. `planning` bounds planning, `worker` each call a worker makes, and the rest are stored on their steps but not yet enforced: an evaluation command, a human-input stage, or a review runs until it ends or the run is cancelled ([budgets.md](budgets.md)). `inkunactl` also takes `approval` as how long it waits at each prompt ([cli.md](cli.md#time-limits)). |
| `notifications.desktop` | `true` | Native notifications for input requests and run completion. |
| `secrets[].name` | | Upper-case environment-variable style name. Declared twice is an error. |
| `secrets[].description`, `required` | | Informational. |
| `repositories[]` | empty | The connected projects ([Projects](#projects)). `name` and `path` are required, and no two entries share a name; `defaultRuntime` falls back to the orchestrator runtime, or is chosen when that is not set ([The default runtime](#the-default-runtime)). `rules` overrides `.inkuna/rules.yaml`. `docs` is the documentation root indexed for the project (see [docs-index.md](docs-index.md)); it must be relative to the repository and stay inside it. |
| `repositories[].tracker` | empty | Lowers, on this machine, what the repository's `.inkuna/tracker.yaml` lets Inkuna write to its tracker; it can switch a kind or update off, never on. `writes` keeps only the kinds it lists (`status`, `comment`, `edit`, `create`), and `[]` allows none; `updates.start`, `.result`, and `.done` set to `false` turn that update off. A key left out keeps the repository's setting. The Settings view edits it from the repository's row, beside what the repository allows and what is left on this machine. See [mcp-and-trackers.md](mcp-and-trackers.md#the-machines-override). |
| `agents.directories` | `<data dir>/agents` | Extra global agent directories, searched after built-ins and before the repository. |
| `stages.directories` | `<data dir>/stages` | Global stage library directories. Each `*.yaml` file directly in one holds `version: 2`, `stages:`, and `groups:` in the rules schema, and no rules; every registered repository's rules can use what they define. A definition there replaces a built-in one with the same name, and a repository's own replaces it ([rules.md](rules.md#where-definitions-come-from)). A directory that does not exist adds nothing. A blank entry is refused. A file that does not parse, a definition that fails its checks, or a name two files define is shown in Settings under **Stage library** and by `inkunactl stages list`, but never blocks a save: the files are edited outside `inkuna.yaml`, and a plan that uses a broken definition is refused instead. The files are read again for every plan, approval, and rules edit, so an edit applies without a restart. |
| `linear.endpoint` | Linear production API | GraphQL endpoint. |
| `github.host`, `protocol`, `binary` | `github.com`, `https`, `gh` | Passed to the GitHub CLI. |
| `routing.bands.<runtime>` | built-in [`policy.v2.json`](../internal/routing/policy.v2.json) | Complexity-to-model bands for one runtime. The bands must cover scores 1 to 10 in order with no gaps or overlaps, and each needs a `model`; `reasoningEffort` is optional. A runtime left out keeps the built-in bands. The built-in Codex and Claude Code bands are one score wide: a model covers a run of scores and each point inside it raises the effort, from `gpt-6-luna` or `haiku` at `medium` for 1 to `gpt-6.1-sol` or `opus` at `xhigh` for 10 (the table is in the [README](../README.md#how-a-task-flows)). Custom bands do not change the policy version recorded on a plan; each routed step records the model and effort it was given. A new built-in policy does change it, and a plan made under the old one must be planned again before it is approved. |
| `limits.run.activeTime`, `.calls`, `.cost` | no limit | The limits on each run as a whole ([ADR-021](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/021-run-limits.md)). `activeTime` is a Go duration of at least `1ms`, `calls` a whole number above zero, and `cost` an amount in US dollars above zero with at most six decimal places (`20`, `2.50`), read from its text and kept in millionths of a dollar. Active time is the time a run works: from when it starts or resumes until it finishes or pauses, without the time it waits for a person (an approval, a permission, an answer, or a review pause, from the moment the run waits until it is answered, even while another of its stages still works) and without the time Inkuna is not running. A run takes its limits when it starts and again each time it resumes, and keeps them with itself, so a change applies to runs that start or resume afterwards. Settings keeps the section on a save. A run that reaches a limit stops and fails, naming it, and resumes once the limit is raised or removed ([budgets.md](budgets.md#run-limits)). |
| `repositories[].limits.run` | empty | The same keys for one project's runs, each in place of the global one; a key left out keeps the global value. It lives in `inkuna.yaml` on this machine and never in the repository, so a repository cannot raise its own limits. |
| `checks.logBytes` | `1048576` (1 MB) | Bytes of each evaluation command's output kept as its check log: the first quarter and the last three quarters, with a marker for what was left out between them ([rules.md](rules.md#stages)). `0` or absent keeps the default; a value set must be between 4096 and 67108864 (64 MB). Runs started before a change keep the cap they started with. |
| `budgets.*` | see above | Caps, in bytes, on what a worker's context envelope carries ([agents.md](agents.md#budgets)). `0` or absent keeps the default; a value set must be at least 1024. Runs started before a change keep the budgets they started with. |
| `pricing.models.<model>` | built-in [`prices.v2.json`](../internal/pricing/prices.v2.json) | A model's prices in US dollars per million tokens, by the id the runtime reports, in lower case. The entry replaces the model's built-in price or adds one. `input` and `output` are required; `cacheWrite` defaults to `input`, `longCacheWrite` to `cacheWrite`, and `cacheRead` to `input`. Calls are recorded under the built-in table's version. See [Model prices](#model-prices). |
| `pricing.premiumRequest` | not priced | US dollars per Copilot premium request. Without it Copilot calls have no cost; with it they are estimated from the premium requests Copilot reports. `0` prices them at nothing. |
| `mcpServers[]` | empty | MCP servers a rule stage or an agent grants its steps by name; see [MCP servers](#mcp-servers). |
| `approvals.starters` | empty | The principal IDs that may start a run from a plan someone else approved, such as a CI job's or a service's. An approval's own approver may always start it; anyone else's start is refused unless they are listed here, and the policies may still refuse it at `run.start` ([ADR-011](https://github.com/inkuna-ai/inkuna/blob/main/docs/adr/011-approvals.md)). |
| `extensions.<name>` | empty | Settings for an extension a binary that embeds Inkuna builds in ([extensions.md](extensions.md#configuration)). Inkuna keeps each section as written, except that aliases in it are expanded when the file is read, so a save never writes a reference to an anchor elsewhere in the file, and hands it to the extension of that name when the app starts; the extension decodes it strictly and its errors stop startup, naming `extensions.<name>`. A section for an extension that takes no configuration also stops startup. A section for an extension the build does not have, such as in Inkuna's own app or `inkunactl` reading an embedding product's file, is kept and ignored, and Doctor reports it as missing. A changed section takes effect at the next start. `extensions.otel` is the OpenTelemetry extension's ([extensions.md](extensions.md#opentelemetry-export)). |
| `outbox.maxBacklog`, `outbox.maxDeadLetters` | `100000` each | Per sink: undelivered records it holds before the oldest become dead letters, and dead letters it keeps before the oldest are discarded and counted ([extensions.md](extensions.md#delivery)). A value set must be positive. Only a binary that embeds Inkuna with sinks queues anything. |
| `outbox.deadLetterAfter` | `24h` | How long a sink may refuse one record, counted from its first refusal of that record in a row, before the record is set aside and the sink is given the next. A refusal the sink marks as permanent is set aside at once. |
| `outbox.keepDelivered`, `outbox.keepDeadLetters` | `720h`, `2160h` | Positive Go durations: how long a record every sink that would receive it has taken stays in the outbox, and how long a dead letter does. A sink added later is given only what is still kept. |
| `outbox.sinks.<name>.kinds` | every kind | Narrows an audit sink, by audit kinds, or an event sink, by run event kinds, named as Doctor and `inkunactl sinks` name it, to the kinds listed ([extensions.md](extensions.md#audit-sink)); the rest are passed over and count as taken. It can never widen what a sink receives. A kind this version does not record, a kind listed twice, or an empty list is refused, and so, when the app starts, is narrowing a usage sink, whose sums must add up, narrowing a sink by the other sort's kinds, or naming a sink the build does not have, since a misspelt name would leave the sink it meant receiving every kind. The Settings view does not edit the section, and keeps it on a save. The whole section takes effect at the next start. |
| `remoteAgents[]` | empty | External A2A agents connected as read-only advisors; see [remote-a2a.md](remote-a2a.md). `name` cannot be a built-in agent's. `cardUrl` and the pinned endpoint must be `https` on the same origin. `secret` must be declared under `secrets` and is never exported to a worker. `auto` lets the orchestrator pick the agent for read-only `auto` stages; without it only a rule naming the agent uses it. `sendArtifacts` inlines upstream text artifacts up to `maxArtifactBytes` (default 262144, at most 1048576). `pinned`, `description`, and `skills` are written when the card is reviewed; an entry without `pinned` cannot be enabled. `allowInsecure: true` permits plain HTTP and private addresses for an agent under development and can only be set by hand. |

Validation rejects: unsupported versions, a budget between 1 and 1023 bytes or below zero, runtimes that are not declared, runtime declarations that break the rules under [Declaring runtimes](#declaring-runtimes), `userConfig` or `userMcp` on a template, `antigravity`, or `grok`, a `userMcp` that names a server twice or names one `mcpServers` declares, negative limits, a run limit at or below zero or a `cost` with more than six decimal places, an `outbox` bound of zero or less or a sink narrowed to no kind, an unknown kind, or one twice, lower-case or duplicate secret names, runtime secrets not declared in `secrets`, repositories without a name or path, duplicate repository names, a `docs` directory that is absolute or escapes the repository, a repository `tracker.writes` that names an unknown kind or one twice, invalid GitHub protocols, malformed durations, routing bands that name an unknown runtime or do not cover 1 to 10 exactly once, a model price without `input` or `output`, with a negative or non-finite rate, or under an id that is not lower case, a negative premium request price, a runtime named `remote` (reserved for remote agents), and remote agents with a reserved, built-in, or duplicate name, a card URL or pinned endpoint that is not `https` (without `allowInsecure`) or carries credentials, a pinned endpoint on another origin than the card, an undeclared secret, or `enabled` without a pinned card, and MCP servers that break the rules under [MCP servers](#mcp-servers).

## MCP servers

`mcpServers` lists the MCP servers this machine offers workers. A rule stage's `mcp` list ([rules.md](rules.md#stages)) and an agent's ([agents.md](agents.md#file-format)) grant them by name; a step gets both lists, and Inkuna starts, or connects to, those servers and no others for it ([architecture.md](architecture.md#mcp-servers-a-step-is-granted)), unless a runtime names some of the user's own servers in `runtimes.<name>.userMcp` ([Your own MCP servers](#your-own-mcp-servers)). The design is [mcp-and-trackers.md](mcp-and-trackers.md).

| Field | Required | Meaning and validation |
| --- | --- | --- |
| `name` | yes | Lower-case letters, digits, and dashes, starting with a letter, at most 63 characters, unique. Not a name a CLI gives a tool or a permission kind (`bash`, `view`, `create`, `edit`, `glob`, `grep`, `task`, `skill`, `sql`, `shell`, `write`, `read`, `url`, `memory`, `powershell`), because Copilot reads a server's name alone as all its tools. |
| `description` | no | Shown on the approval screen and to the worker. At most 500 bytes. |
| `command` | one of `command` and `url` | An argv array Inkuna's runtime starts directly, never through a shell. |
| `url` | one of `command` and `url` | A streamable HTTP endpoint: `https`, or `http` only to `localhost` or a loopback address, without credentials in it. |
| `env` | no | For a `command`: the server's environment variable, an upper-case name that is not one every CLI is started with (`PATH`, `HOME`, …), mapped to a declared secret. |
| `bearer` | no | For a `url`: a declared secret sent as `Authorization: Bearer`. |
| `tools` | no | The server's tools a worker may call: letters, digits, underscores, dots, and dashes. Empty means every tool. A Claude Code allow rule in your own settings for the server's other tools is left out of a step given it. A Claude Code worker never loads the working directory's `.claude/settings.json` or `.claude/settings.local.json`, so a rule there allows nothing. |
| `tracker` | no | `linear` or `github`: the server reaches that issue tracker. It must list its `tools`, and only ones that read, because every change to a tracker waits for a person's approval ([mcp-and-trackers.md](mcp-and-trackers.md#changes-an-agent-asks-for)). Which tools only read is the declaring person's call; the approval screen shows the list. |

A server's secrets resolve, like any secret, from the environment and then the keychain, when a step granted the server starts. A step whose server's secret is not set fails before its CLI starts, and so does one whose secret is shorter than 8 bytes, which Inkuna could not hide in the events and output it keeps, or one granted a server `inkuna.yaml` no longer declares. A server a step is granted that changed in `inkuna.yaml` after the plan was made, even under the same name, is refused at approval; plan the task again. A secret a server uses cannot be removed from `secrets` until the server stops using it. A Claude Code step granted a server with secrets runs its shell commands in Claude Code's sandbox, which keeps them from reading those secrets ([architecture.md](architecture.md#mcp-servers-a-step-is-granted)); on Linux that needs bubblewrap and socat installed, and on Windows it is not available, so such a step fails before it starts and says why. The MCP servers panel in Settings edits this list; the Agents view and the Rules editor each have an MCP servers field beside Skills.

## Model prices

Every model call records a cost and where that figure came from ([architecture.md](architecture.md#cost-accounting)). When the runtime reports no cost, Inkuna estimates one from the call's tokens with a pricing table. The built-in table, [`internal/pricing/prices.v2.json`](../internal/pricing/prices.v2.json), holds Anthropic's, OpenAI's, Google's, and xAI's published prices, each with the page it was read from and the day it was read; a model it does not list has no price, and its calls are recorded as unknown rather than free. Prices that change get a new table version.

`pricing.models` adds models the table lacks, such as a model a template runtime runs, or replaces a built-in price that differs for you. A dated snapshot id (`claude-haiku-4-5-20251001`) takes its model's price unless it has its own. Some built-in prices hold only up to a prompt length (Haiku 5.5 up to 100,000 tokens, Grok 4.5–4.7 under 200,000 tokens, OpenAI's models up to 272,000 input tokens); a call is always priced at the shorter tier.

Copilot bills premium requests, not tokens: each prompt costs its model's multiplier (0.33 for Claude Haiku 4.5, 1 for Claude Sonnet 5), whatever tokens it used. Inkuna records the premium requests Copilot reports at the end of each call and leaves the cost unknown until `pricing.premiumRequest` names a price. A call cut off before that report, or on a model that takes no premium requests, reports none and stays unknown.

The Model prices panel in Settings lists the built-in prices with their source, marks each model `inkuna.yaml` prices as an override or an addition, and edits them; clearing a cache rate leaves it out so its default applies.

## Declaring runtimes

A runtime is a headless CLI that agents run on. `codex`, `claude`, `copilot`, `antigravity`, and `grok` are built in: they exist whether or not `runtimes:` lists them, and their entries only adjust the binary, the exported secrets, `userConfig`, and `userMcp`. Any other name (lowercase letters, digits, and dashes, 32 at most) adds a runtime, in one of two forms.

**A preset copy** sets `preset` to a built-in name. Inkuna builds the arguments itself, exactly as it does for that built-in, including the CLI's sandbox and tool limits for read-only and worktree-write steps. Use it for a second installation or a wrapper that accepts the same flags. It takes no template fields.

**An argument template** describes a CLI Inkuna has no adapter for:

| Field | Meaning |
| --- | --- |
| `args` | Arguments for every run. |
| `readOnlyArgs` | Appended for read-only steps: the flags that keep the CLI from changing files. Required: without them a read-only step would run the CLI in whatever mode it defaults to, so a template that leaves them out is refused. |
| `writeArgs` | Appended for worktree-write steps. Left empty, the runtime is read-only: plans and runs that give it a step that writes are refused. |
| `stdin` | `prompt` writes the prompt to standard input; `none` expects `{prompt}` in the arguments. One of the two must deliver the prompt for read-only steps and, when `writeArgs` are declared, for steps that write. |
| `output` | How stdout is read: one of the built-in event streams (`claude-stream-json`, `codex-json`, `copilot-json`, `antigravity-stream-json`, `grok-streaming-json`), or `text`, where every line is a message and the last JSON object in the output is the step's structured result. |
| `versionArgs` | The health probe, `--version` by default. |

Templates accept a fixed set of placeholders, each replaced inside a single argument: `{prompt}`, `{model}`, `{reasoning_effort}`, `{schema}` (the output JSON schema as text), and `{schema_path}` (a temporary file holding it). An argument whose placeholder has no value is dropped, together with the flag before it when the argument is only the placeholder, so `--model {model}` disappears when routing leaves the model to the CLI.

Least privilege is kept for declared runtimes:

- The binary is started directly with the expanded arguments, never through a shell, so nothing in a prompt or a model name can add arguments or run commands.
- A template that contains a flag or value that switches a CLI's own permission checks off (for example `--dangerously-skip-permissions`, `--yolo`, `--allow-all-tools`, `--no-sandbox`, `bypassPermissions`, `danger-full-access`) is refused when it is saved or loaded. The list is a guard rail, not a proof: what a template's flags allow is the responsibility of whoever declares it, which is why write access has to be declared explicitly.
- The worker environment is the same non-secret baseline as for the built-ins plus the secrets listed for that runtime.
- A runtime's capabilities say whether it starts no MCP server beyond those a step is granted, and name the user's own servers it gives every step (`userMcp`). It starts none beyond them on every built-in CLI unless `userMcp` names some, `userConfig` or not. Inkuna cannot know it about a template, and says so. A template cannot be given MCP servers at all (`mcpServers: false` in its capabilities).

### What a worker's CLI loads

A worker starts from the CLI's own system prompt plus Inkuna's prompt and the repository's instructions (`CLAUDE.md`, `AGENTS.md`). Without `userConfig`, the built-in adapters leave the user's personal setup out:

- **Claude Code** keeps loading the user's settings, because an `apiKeyHelper` or provider environment there is how some users sign in, but overrides what they would add: hooks are off (the repository's too), as are auto-memory, the global `CLAUDE.md` and rules in the configuration directory, an output style, skills, and slash commands.
- **Codex** skips `config.toml`, and with it the MCP servers, hooks, and default model it declares; authentication still comes from `CODEX_HOME`. Its skill listing is off. A global `~/.codex/AGENTS.md` still loads; Codex has no switch for it.
- **Copilot** loads none of the user's installed plugins and starts none of their MCP servers: before each call Inkuna asks Copilot which servers it would start (`copilot mcp list --json`) and disables each one, and when Copilot cannot list them the worker does not start. User hooks still load; Copilot has no switch for them. Its shell commands run in its OS sandbox, which on Linux needs bubblewrap (`bwrap` 0.5 or later); without it they fail.
- **Antigravity** loads nothing from the user's `~/.gemini` but the sign-in and the `gcp` and `modelProvider` settings. It does not take `userConfig` or `userMcp`; a server you declare under `mcpServers` works, except that a step cannot have both commands and a server that is given a secret, which a command could read ([architecture.md](architecture.md#antigravity-secrets-or-commands)). A worker does not start in a repository whose `.agents` folder (or `.agent`, `_agents`, `_agent`) holds an `mcp_config.json`, a `hooks.json`, or a plugin, because `agy` would start what they name outside the step's permissions; the error names the file.
- **Grok Build** runs with an isolated `GROK_HOME` holding only a private copy of the user's sign-in files, a `managed_config.toml` that locks MCP servers and hooks to what the step is granted (`allow_managed_mcp_servers_only = true`, `enable_all_project_mcp_servers = false`, `allow_managed_hooks_only = true`), and a `config.toml` that disables Claude, Codex, and Cursor compatibility loading, `.envrc`, remote managed MCP gateways, and saved approvals while declaring only the step's granted servers. `HOME` stays the user's for git and toolchains. It does not take `userConfig` or `userMcp`; a step cannot have both commands and a server that is given a secret, and a worker does not start if a repository's `.grok/config.toml` defines an MCP server with the same name as a granted server, since Grok gives a project file priority over `GROK_HOME/config.toml`.

Set `userConfig: true` on a runtime whose workers need that setup, for example a Codex provider or a team's hooks. Some limits apply whatever the setting: Inkuna still picks the tools, workers get no subagents or web access (except on Antigravity, which has [no switch for either](#antigravity-on-each-platform)), and workers start only the MCP servers their step is granted and those `userMcp` names. Codex is told to switch off every other server in `config.toml`, and Copilot every other server it lists. With `userConfig`, an orchestrator that has no `orchestrator.model` uses the model in the CLI's own configuration; without it, Codex uses its built-in default. See [architecture.md](architecture.md#what-a-workers-cli-loads) for the flags and the token savings.

### Signing in to Antigravity

Connections shows whether `agy` is signed in, and signs in with `agy login`, which opens the browser. On a machine with no browser, run `agy login --no-browser` in a terminal: it prints a URL and takes the code back. Inkuna checks the sign-in before each Antigravity worker starts, because a signed-out `agy` waits a minute for a browser before it fails. The step fails at once and says how to sign in.

A Gemini API key works in place of an account, for a machine where nobody can sign in. It takes both of these:

- `"modelProvider": "gemini"` in your own `~/.gemini/antigravity-cli/settings.json`. Without it `agy` ignores the key.
- `GEMINI_API_KEY` in `secrets`, and listed under `runtimes.antigravity.secrets`. A key set only in your shell does not reach a worker.

`agy` checks only that a key is there, so a wrong one shows as signed in and fails on the first call, with Google's reason.

### Signing in to Grok Build

Connections shows whether `grok` is installed, its version (`grok version`), and whether it is signed in (`grok whoami --format json`), and signs in with `grok login`, which opens the browser. On a machine with no browser, run `grok login --device-auth` in a terminal. Grok Build works with The X Subscription (Plus, Premium, Super, Ultra, or Team plans) or an `XAI_API_KEY` API key.

An `XAI_API_KEY` works in place of an account login when declared in `secrets` and listed under `runtimes.grok.secrets`; a key set only in your shell does not reach a worker. Because `grok whoami` ignores `XAI_API_KEY`, Inkuna treats a configured `XAI_API_KEY` as signed in and configures the worker's isolated `GROK_HOME/config.toml` to use it when no account sign-in is present; an invalid key fails on the first API call.

Inkuna checks the platform and sign-in before each Grok Build worker starts. Linux requires glibc 2.28 or later (musl distributions such as Alpine are not supported); on an unsupported platform, Doctor, Connections, and worker startup refuse before running `grok`.

### Antigravity on each platform

[install.md](install.md#install-commands) has the install command for each platform. Antigravity is then a built-in runtime with nothing to declare: choose it for a project, an agent, or a step, or add another copy of it in the Runtimes view. An entry in `inkuna.yaml` is needed only for another binary or for secrets:

```yaml
runtimes:
  antigravity:
    binary: /opt/antigravity/agy   # agy on PATH when left out
    secrets: [GEMINI_API_KEY]      # only to sign in with a key
```

| Platform | Checked with the real `agy` |
| --- | --- |
| macOS | Yes, on 1.6.2 and 1.6.3 with a personal Google account: read-only and writable steps, commands, resumed sessions, MCP servers, sign-in, and every routed model and effort. |
| Linux | In part, on 1.6.2: headless runs in a container with an account. A signed-in account's token file is linked into the worker's directory, which only tests with a stand-in CLI have checked. Needs glibc 2.28 or later, so not Alpine. |
| Windows | No. Inkuna's tests pass there with a stand-in CLI, and nobody has run the real one. |

What differs from the other runtimes, on every platform:

- **Commands run in no OS sandbox.** Only the command lines the step allows run, but one that runs has your user's access, as on Claude Code. `agy` has a sandbox, which Inkuna does not use: the model can ask to leave it.
- **Commands or a server's secrets, not both.** See [What a worker's CLI loads](#what-a-workers-cli-loads), which also says which repositories a worker does not start in.
- **Web search and subagents stay on.** `agy` has no rule or setting that takes them away, so a worker, a read-only one or the orchestrator included, can send a search query to Google. It cannot open a page. A subagent gets the same denials as its worker: checked on 1.6.3, it could not write a file, run a command, or read a file where the worker could not.
- **No tool to list or search files.** `agy` reads files by name and uses commands for the rest, so a step that has to explore needs those commands allowed, such as `git ls-files`. Without them the worker guesses names, or waits for you to allow one.
- **No `userConfig` and no `userMcp`.** Declare a server under `mcpServers` instead.
- **A refused call can end the turn.** `agy` stops at a call that no rule covers, such as a command you have not allowed on a step that has others, or reading `.git`. If you allow it the step goes on, and otherwise a turn that had no result yet fails and names the call.
- **Costs are estimates.** `agy` reports tokens and no cost, so a cost is worked out from [Model prices](#model-prices), and is what the Gemini API would charge, whatever your plan bills.
- **Gemini Carbon has no `xhigh` effort,** so routing stops at `high` for the highest score.
- **Business and enterprise accounts are not checked.** Their administrators can change what `agy` allows.

### Grok Build on each platform

Grok Build is in beta. [install.md](install.md#install-commands) has the install command for each platform. Grok Build is then a built-in runtime with nothing to declare: choose it for a project, an agent, or a step, or add another copy of it in the Runtimes view. An entry in `inkuna.yaml` is needed only for another binary or for secrets:

```yaml
runtimes:
  grok:
    binary: /opt/grok/grok         # grok on PATH when left out
    secrets: [XAI_API_KEY]         # only to sign in with an API key
```

Grok Build works with The X Subscription (Plus, Premium, Super, Ultra, or Team plans) via `grok login` or `grok login --device-auth`, or with an `XAI_API_KEY` API key ([Signing in to Grok Build](#signing-in-to-grok-build)).

| Platform | Checked with the real `grok` |
| --- | --- |
| macOS | Yes, on 2.0.31 with The X Subscription (Premium): read-only and writable steps, commands, resumed sessions, MCP isolation, sign-in, efforts, and `TestGrokLive`. |
| Linux | No live run against the real `grok`; Inkuna's tests pass there with a stand-in CLI. Needs glibc 2.28 or later; musl distributions such as Alpine are refused before `grok` starts. |
| Windows | No. Inkuna's tests pass there with a stand-in CLI, and nobody has run the real one. Grok Build has no OS sandbox for shell commands on Windows. |

What differs from the other runtimes, on every platform:

- **Grok Build is in beta.** Flags, streaming events, and available models may change between CLI releases; `task test:provider:grok` runs one small live step to catch regressions.
- **Commands or a server's secrets, not both.** A step cannot have both shell commands and an MCP server that is given a secret, because a command could read the server's configuration or environment; planning drops an agent's server with a note and refuses a stage's pair, matching Antigravity ([architecture.md](architecture.md#antigravity-secrets-or-commands)).
- **No `userConfig` and no `userMcp`.** Every worker runs in an isolated `GROK_HOME` with Claude, Codex, and Cursor compatibility discovery, `.envrc`, remote managed MCP gateways, and saved approvals switched off. Declare MCP servers under `mcpServers` instead.
- **Repository `.grok/config.toml` shadowing is refused.** A worker does not start if a repository's `.grok/config.toml` defines an MCP server with the same name as a granted server, since Grok gives a project file priority over `GROK_HOME/config.toml`.
- **MCP server fields cannot contain `$VAR`, `${VAR}`, or `$$`.** Grok expands environment variable syntax inside `config.toml` `env` and `headers` values; Inkuna refuses granted server values containing those sequences rather than letting Grok alter credentials.
- **Structured output is asked in the prompt.** Grok's `--json-schema` flag is rejected on OAuth and subscription logins, so Inkuna sends the handoff and orchestrator schemas in the prompt and parses the final JSON object, like Copilot.
- **A refused call cancels the turn.** Under `--permission-mode dontAsk`, a tool call or command outside the step's allowlist cancels the turn and clears any earlier partial JSON; if you grant the permission, the step continues in the next turn.
- **`grok-4.5` has no `xhigh` effort,** so routing stops at `high` for score 3 and moves to `grok-4.6` at score 4.
- **Subscription costs are estimates.** API-key runs record the cost `grok` reports; subscription runs omit per-token cost, so Inkuna estimates API-equivalent cost from [Model prices](#model-prices) and notes that it is not what your subscription bills.

### Your own MCP servers

`runtimes.<name>.userMcp` gives every step on one runtime some of the MCP servers the user set up in that CLI, with all their tools, separately from `userConfig`. Names are the CLI's own: what `claude mcp list` prints before the colon (`linear-server`, `claude.ai Gmail`, `plugin:postman:postman`), or the names `codex mcp list` and `copilot mcp list` print. In the Runtimes view, editing a built-in runtime or a preset copy lists the CLI's servers on request, with what the CLI says of each, a box to tick each into `userMcp`, and a Sign in button for a server that needs it. Listing waits on Claude Code, which connects to every server to list them.

Nothing reviews what a step changes through these servers, a tracker's own included: the approval screen says so beside each step's list. A server that should only read, or only expose some tools, belongs in [`mcpServers`](#mcp-servers) with a `tools` list instead.

- **Signing in.** Before a step starts, Inkuna asks its runtime about each server. One that needs signing in pauses the step with an inbox request: Sign in runs the CLI's own sign-in (`claude mcp login`, `codex mcp login`), which opens the browser, and the step starts with the server; Skip starts it without. Copilot has no sign-in command; sign in to a Copilot server with `/mcp` in `copilot`. A server that is gone, switched off, or failing is left out with a note on the timeline, and so is one the CLI says did not start once the call is under way.
- **Secrets.** Claude Code and Copilot start the servers from their own configuration, which Inkuna does not read. A Claude Code worker given any of them runs its shell commands in Claude Code's sandbox, which keeps them from `~/.claude.json` and from `ps`, so it needs macOS's `sandbox-exec`, or bubblewrap and socat on Linux, and does not start without them. Codex workers skip `config.toml`, so Inkuna reads each server's entry from `codex mcp get --json` and hands it to Codex as overrides, with its secrets in Codex's own environment, kept from the model's shell as for a declared server; a variable the entry only names comes from Inkuna's own environment. With `userConfig`, Codex loads the servers from `config.toml` itself.
- **Plans.** A plan records each runtime's `userMcp`, and approval refuses one whose runtimes name other servers by then; plan the task again. A step moved to another runtime on the approval screen takes that runtime's servers. Planning calls and peers are given none.

An added runtime has no built-in model bands. Until `routing.bands.<name>` lists some, steps on it carry an empty model and the CLI uses its default. `orchestrator.runtime`, a repository's `defaultRuntime`, and `routing.bands` must name declared runtimes. Agents, rules, and project defaults carry only the name; planning and starting a run resolve it and refuse a runtime that is not declared.

The Runtimes view under Configure lists every runtime, adds one from a preset or a blank template, edits it, tests the connection (binary resolution plus the version probe), and removes it. Removing an added runtime also removes its routing bands; "removing" a built-in resets it to its defaults.

## Editing in the app

Settings covers every field above except `runtimes`, which has its own view (see [Declaring runtimes](#declaring-runtimes)), `remoteAgents`, which the Agents view manages because a pinned card can only come from fetching and reviewing one, and `budgets` and `checks`, which have no control and are edited in the file. A Settings save always carries both as last saved; for `remoteAgents` the Go side enforces it, whatever the form submits. `extensions` never reaches the view at all, and a save keeps every section as it was when the app started. Save sends the whole file through the same Go validation as a load; when it is refused, each problem is shown beside the control it is about and nothing is written. A blank field shows the value it resolves to as its placeholder.

A field that an environment variable currently overrides carries an `overridden by $VARIABLE=value` badge and is read-only, because an edit would not take effect in this process; the file value is kept as it is.

The Orchestrator panel's **Jev** section is the one place to see whether Jev staffs plans and to set it up. Its status comes from Go with the configuration:

- **Active**: "Jev staffs first; unsure stages go to" the orchestrator runtime, or each project's default runtime when none is set, and whether the key comes from the environment or the keychain.
- **Off**: `orchestrator.jev.disabled` (the **Use Jev when a TypeSafe key is available** checkbox) or `orchestrator.disabled` is set.
- **Not set up**: no `TYPESAFE_API_KEY` resolves. Its link goes to the key field.
- **Key rejected**, **Unreachable**, or **Request refused**: what TypeSafe answered the last time the doctor check or a plan asked it with the key in use, and when. A later answer clears it, and so does a different key. A request is refused when TypeSafe turns it down for something other than the key, such as a model it does not have.
- **Key unreadable**: the keychain would not give the key.

The key field stores `TYPESAFE_API_KEY` in the keychain through `SaveTypeSafeKey`, which then asks TypeSafe whether it accepts the key, the way the doctor check does, so the status changes at once. The value is cleared from the form before it is sent and never shown back. It is not declared in the `secrets` block: every check a repository runs gets the declared secrets, and this key is for planning alone. **Remove key** deletes it from the keychain. A key in the environment wins over the keychain for that launch, and the panel says so. The **Jev model** and **Jev confidence floor** fields edit `orchestrator.jev.model` and `orchestrator.jev.minConfidence`, with their defaults as placeholders.

Repository and agent directory paths can be chosen with the native folder picker. A secret's row offers two removals: **Remove value** deletes only the keychain entry, and **Forget** (after a confirmation) also removes the declaration from `inkuna.yaml` and every runtime export of it. Storing or removing a value never discards unsaved edits elsewhere on the page, and the view reloads when the configuration is saved from somewhere else unless it holds unsaved edits.

## Locating binaries

Inkuna resolves bare executable names (`gh`, `claude`, `codex`, `copilot`, `git`, `go`, `node`, `npm`) through `PATH`. A desktop app launched from Finder, Spotlight, or `wails dev` inherits the minimal login `PATH` rather than the shell's, so on startup Inkuna appends well-known install directories that exist on disk: first the version managers (Volta, asdf, mise, fnm, and the nvm default version, whose `default` alias is followed through `$NVM_DIR/alias`, including custom aliases and `lts/*`), then Homebrew (`/opt/homebrew/bin`, `/usr/local/bin`), `~/.local/bin`, `~/.claude/local`, `~/.npm-global/bin`, Bun, Cargo, and Go. Version managers come first because the shell puts them ahead of Homebrew too: with both an nvm node and a Homebrew one installed, workers run nvm's, as the terminal does. The exception is an nvm `default` alias that names no installed version (`system`, a version that is not installed, or no `default` at all): the shell then runs the node outside nvm, so nvm's newest version is added last, as a fallback. For `GOPATH` lists, only the first entry's `bin` is added, matching `go install`. Existing `PATH` entries keep priority and nothing is prepended. Worker processes inherit the same widened `PATH`. If a tool lives somewhere else, set its absolute path:

| Tool | `inkuna.yaml` | Environment variable |
|---|---|---|
| `codex`, `claude`, `copilot`, `antigravity`, `grok` | `runtimes.<name>.binary` | `INKUNA_CODEX_BINARY`, `INKUNA_CLAUDE_BINARY`, `INKUNA_COPILOT_BINARY`, `INKUNA_ANTIGRAVITY_BINARY`, `INKUNA_GROK_BINARY` |
| `gh` | `github.binary` | `INKUNA_GITHUB_BINARY` |
| `git`, `go`, `node`, `npm` | not configurable in the file | `INKUNA_GIT_BINARY`, `INKUNA_GO_BINARY`, `INKUNA_NODE_BINARY`, `INKUNA_NPM_BINARY` |

The environment variable wins when both are set. The health check on the Projects page names the applicable override for each missing tool.

## Environment variable overrides

Every variable is optional and wins over the file.

| Variable | Overrides |
| --- | --- |
| `INKUNA_CONFIG` | Path to `inkuna.yaml` |
| `INKUNA_DATA_DIR` | Data directory (SQLite, artifacts, worktrees, global agents) |
| `LINEAR_API_KEY` | Linear credential for this launch (also resolvable from the keychain) |
| `TYPESAFE_API_KEY` | TypeSafe credential for Jev for this launch (also resolvable from the keychain) |
| `INKUNA_LINEAR_ENDPOINT` | `linear.endpoint` |
| `INKUNA_LINEAR_TIMEOUT` | `timeouts.linear` |
| `INKUNA_HEALTH_TIMEOUT` | `timeouts.health` |
| `INKUNA_AUTHENTICATION_TIMEOUT` | `timeouts.auth` |
| `INKUNA_MAX_CONCURRENCY` | `concurrency.maxWorkers` |
| `INKUNA_MAX_TASKS` | `concurrency.maxTasks` |
| `INKUNA_CHECK_LOG_BYTES` | `checks.logBytes` |
| `INKUNA_PLANNING_TIMEOUT` | `timeouts.planning` |
| `INKUNA_WORKER_TIMEOUT` | `timeouts.worker` |
| `INKUNA_VERIFIER_TIMEOUT` | `timeouts.verifier` |
| `INKUNA_APPROVAL_TIMEOUT` | `timeouts.approval` (also stored on human-input stages) |
| `INKUNA_RUN_ACTIVE_TIME` | `limits.run.activeTime`, for every project's runs |
| `INKUNA_RUN_CALLS` | `limits.run.calls`, for every project's runs |
| `INKUNA_RUN_COST` | `limits.run.cost`, for every project's runs |
| `INKUNA_ORCHESTRATOR_RUNTIME` | `orchestrator.runtime` |
| `INKUNA_ORCHESTRATOR_MODEL` | `orchestrator.model` |
| `INKUNA_ORCHESTRATOR_JEV_DISABLED` | `orchestrator.jev.disabled` (boolean) |
| `INKUNA_DESKTOP_NOTIFICATIONS` | `notifications.desktop` (boolean) |
| `INKUNA_STAGE_DIRECTORIES` | `stages.directories`, replaced whole by a list separated like `PATH` (`:` on macOS and Linux) |
| `INKUNA_CODEX_BINARY` | `runtimes.codex.binary` |
| `INKUNA_CLAUDE_BINARY` | `runtimes.claude.binary` |
| `INKUNA_COPILOT_BINARY` | `runtimes.copilot.binary` |
| `INKUNA_ANTIGRAVITY_BINARY` | `runtimes.antigravity.binary` |
| `INKUNA_GROK_BINARY` | `runtimes.grok.binary` |
| `INKUNA_GIT_BINARY` | Git executable |
| `INKUNA_GITHUB_BINARY` | `github.binary` |
| `INKUNA_GITHUB_HOST` | `github.host` |
| `INKUNA_GITHUB_GIT_PROTOCOL` | `github.protocol` |
| `INKUNA_GO_BINARY`, `INKUNA_NODE_BINARY`, `INKUNA_NPM_BINARY` | Tool executables used by health checks and verification |
| `INKUNA_APPLICATIONS_DIR` | The folder `inkunactl install` puts `Inkuna.app` in on macOS, instead of `/Applications` ([install.md](install.md#where-everything-goes)) |

Inkuna does not load `.env` files. `.env.example` documents the variables for shell profiles and launchers.

## Secrets

Secrets are resolved by `secrets.Resolver` in this order:

1. The environment variable with the same name, if non-empty.
2. The OS keychain item under service `ai.inkuna.inkuna` (macOS Keychain, Windows Credential Manager, or a libsecret service on Linux), or, in a binary that embeds Inkuna with a secret store of its own, that store ([extensions.md](extensions.md#secret-store)).
3. Otherwise the secret is reported as `missing`; features that need it stay disabled.

Rules that follow from this:

- Values are never written to `inkuna.yaml` or SQLite. The file, the `Configuration()` binding, and `inkunactl config` only expose name, source (`environment`, `keychain`, or an embedding extension's name, and `missing`), and availability.
- A worker process receives extra environment variables only for names listed under `runtimes.<runtime>.secrets` or in the agent's `secrets` frontmatter, and only if those names are declared in the `secrets` block. Anything else is ignored.
- The Linear credential is looked up as `LINEAR_API_KEY`: a session key entered in the Connections screen wins, then the environment, then the keychain. It imports issues and makes the writes a repository's `.inkuna/tracker.yaml` allows; Connections says which writes it may make, and a key that can only read keeps importing.
- The TypeSafe credential for Jev, TypeSafe's judgment model, is looked up as `TYPESAFE_API_KEY`: the environment, then the keychain. It needs no entry in the `secrets` block, and Settings and the setup wizard store it in the keychain without one. Go sends it only to `https://api.typesafe.ai`, which is fixed rather than configured, over https, and never logs it or puts it in an error. Like any secret, it reaches a worker only when it is declared and a runtime or agent lists it. Doctor's `Jev (TypeSafe)` check says where the key came from and whether TypeSafe accepts it, by listing the models the key may use, which costs nothing.
- Runtime event streams are redacted before storage (patterns like `api_key`, `token`, `secret`, `password`, `authorization`).
- The values of the secrets a worker is given, its exported variables and its MCP servers' secrets, are replaced with `[REDACTED]` wherever the worker repeats them in what Inkuna keeps: its events, its failure, and its handoff. A value shorter than 8 bytes could not be told from ordinary text, so a step whose secret is that short does not start, and says which secret to replace with a full credential.

## Setup wizard and CLI

```sh
go run ./cmd/inkunactl setup
```

The wizard asks for the data directory, orchestrator runtime (or `automatic`) and model, an optional TypeSafe API key for Jev, maximum concurrent tasks, desktop notifications, repositories to register, and secrets to store. Secret values are read with terminal echo disabled where a TTY is available and go straight to the keychain; the wizard then writes `inkuna.yaml`. The TypeSafe question defaults to no, and offers to replace a key already in the keychain; the key it stores is not declared in `inkuna.yaml`, as in Settings.

Other commands:

```sh
inkunactl config show            # effective configuration, secret statuses, and Jev's status (no values)
inkunactl config example         # starter inkuna.yaml on stdout
inkunactl init [REPOSITORY]      # add .inkuna/out/ to the repository's .gitignore
printf '%s' "$VALUE" | inkunactl secret set NAME   # value read from stdin, never argv
inkunactl secret delete NAME
inkunactl secret list
inkunactl agents list REPOSITORY
inkunactl agent validate FILE
inkunactl rules show [--expanded] REPOSITORY   # --expanded: shared stages and groups resolved, as planning sees them
inkunactl rules validate FILE
inkunactl stages list [REPOSITORY]             # built-in, global, and (with REPOSITORY) repository shared stages and groups
inkunactl install [--check] [--yes]            # prerequisites, then build and install the app and CLI (docs/install.md)
inkunactl update [--check | --rollback] [--yes] # bring an install up to date with origin/main, or swap the previous build back (docs/install.md#updating)
inkunactl doctor                               # dependencies, authentication, and which build this is
inkunactl version [--json]                     # the version and commit this build was made from
```

`secret set` also declares the name in `inkuna.yaml` when it is new.

`config` adds a `jev` object: its `state` (`active`, `off`, `missing`, or `unreadable`), the key's `keySource`, the `model` and `minConfidence` a plan asks with, and the `escalation` runtime. It never prints the key, and it doesn't ask TypeSafe; `inkunactl doctor` does.

## Finding the version

Every build of the app and `inkunactl` records the version and commit it was built from. To see them:

- `inkunactl version` prints both; `inkunactl version --json` prints `{"version": "...", "commit": "..."}` for the install and update commands.
- `inkunactl doctor` lists them first, as the `Inkuna` check.
- The app's **Settings** screen shows them under its title, beside the data directory.

The version is `git describe --tags --always --dirty` at build time: the nearest tag, or the short commit until the repository has tags, ending in `-dirty` when the checkout had uncommitted changes. The commit is the full hash. `task build` and `task package` stamp both into `internal/version` with `-ldflags -X` (`LDFLAGS` in `Taskfile.yml`); a build without stamps, such as `go install`, `go run`, or a plain `go build`, reports what Go recorded in the binary's build info instead (`version.Current` in `internal/version`):

| Build | Version | Commit |
| --- | --- | --- |
| `task build`, `task package` | `git describe`, such as `v0.2.1-3-gabc1234-dirty` | the full hash |
| `go install github.com/inkuna-ai/inkuna/cmd/inkunactl@v0.2.1` | the module version, `v0.2.1` | `dev`: the module proxy records no commit |
| `go build ./cmd/inkunactl` in a checkout | the pseudo-version Go derives from the nearest tag, such as `v0.2.2-0.20261212133325-e212b11056ae`, ending in `-dirty` when the checkout had changes | the full hash |
| a build with only VCS information | the short commit, ending in `-dirty` when the checkout had changes | the full hash |
| a build with neither, such as `go run` or a test binary, which Go records no VCS information for | `dev` | `dev` |

Go marks a modified checkout's version with `+dirty`; Inkuna reports it as `-dirty`, the suffix `inkunactl update` reads. `inkunactl update` still needs the commit, so it treats an install whose commit is `dev` as built without a version.

The packaged app also carries a release version, which the operating system shows: macOS in the bundle's Get Info, Windows in the executable's properties. Both take numbers only, so it is not `git describe` but `info.productVersion` in `wails.json`, kept equal to the frontend's `version` in `frontend/package.json` and bumped with it for a release. The bundle ID is `ai.inkuna.inkuna`, the service Inkuna's keychain items use; a `wails dev` build is `ai.inkuna.inkuna.dev`, so macOS does not take it for the installed app. The ID must not change once the app is released, since macOS keeps an app's preferences, WebKit storage, and permission grants under it. `package_test.go` fails the build when any of these drifts back to Wails' placeholders.

## Projects

`repositories[]` is the list of connected projects. The database keeps each project's id, which its tasks and runs refer to, and Go brings it in line with the list whenever the file is saved and at startup (`reconcileProjects` in `internal/app/projects.go`), so the two never drift:

- An entry connects its repository, creating its project or bringing back a removed one, and gives the project the entry's name and runtime.
- A connected project whose entry is gone is removed, keeping its history. That covers an entry deleted by hand, which takes effect at the next start, and one a Settings save drops.
- A save that would remove a project with a run that has not ended is refused, and nothing is written.
- A project added to the database before `inkuna.yaml` held the list, which no entry has ever named, is written into the file at startup rather than removed (`projects.listed`, migration 032).

**Projects → Add project** connects a repository. **Choose folder…** opens the native picker, or a path can be typed. Go works out what the folder connects (`InspectRepository`): the main checkout of the git repository the folder is in, which may be a subdirectory or a worktree, and a name, origin's repository name or else the folder's. It refuses a path that is not absolute, not a folder, or not in a git repository, one already connected, naming its project, and a name another entry has. A removed project's repository brings that project back, with its history. `AddProject` then saves the new entry through the same validation and atomic write as a Settings save.

### The default runtime

A project's default runtime runs every step that names none, and plans the project when `orchestrator.runtime` is not set. A runtime set in `inkuna.yaml` or the environment is never replaced. For a project connected without one, Inkuna takes the orchestrator's runtime, and when that is not set either, asks each provider CLI whether it is signed in and takes the first that is:

1. Claude Code
2. Codex CLI
3. Antigravity CLI
4. Grok Build
5. GitHub Copilot CLI, last because it cannot report whether it is signed in, so being installed is enough

The checks are the ones `inkunactl doctor` runs (`prereq.CheckProviders`), and they run when a project is connected, not each time the configuration is read. The project keeps what was chosen in the database. **Add project** and `inkunactl setup` also write it to the entry as `defaultRuntime`; an entry added by hand is left as written, so the same file on another machine is chosen a runtime there.

- **In the app**, the Add project form starts on the choice (`ChooseRuntime`), and any runtime can be picked instead. With none signed in, the form chooses none and says what to sign in to.
- **`inkunactl setup`** offers the choice for each repository it registers. With none signed in it says so, and a runtime left blank is chosen when Inkuna next opens.
- **An entry added to the file by hand** without `defaultRuntime` is chosen one when its project is created, and the project keeps it until that runtime is taken out of the file, when it is chosen another. With none signed in it takes Claude, since there is no form to refuse, and `doctor` says what to sign in to.

Before this, Inkuna saved `orchestrator.runtime: claude` whether or not anyone chose it. A file that says so keeps Claude; choose **Automatic** in Settings → Orchestrator, or delete the line, to follow each project.

**Remove…** on a project card opens what removal would do (`PreviewRemoveProject`): the project's tasks and runs, and the worktrees of its runs still on disk. `RemoveProject(projectID, deleteHistory)` takes its entry out of `inkuna.yaml` and marks it removed (`projects.removed_at`). It is refused while any of its runs has not ended, in memory or as stored, since a run paused for review outlives the process. Removal holds the configuration lock, which starting a run also takes, so none can start meanwhile.

- **Keeping its history**, the default: its tasks and runs stay readable in Tasks and Costs under its name, marked removed.
- **Deleting its history**: its finished tasks are deleted as Tasks deletes them ([data lifecycle](architecture.md#data-lifecycle)), keeping worktrees and branches.

Either way the repository on disk, its branches, its runs' worktrees, GitHub, and Linear are left alone. A removed project takes no new work: planning, approving, resuming, rerunning, retitling, rules and agent edits, branch changes, and tracker writes are refused with a reason that says to connect it again (`workableProject`). Removing a run's worktree from the run view, cancelling, and reading its history still work.

## Desktop Settings screen

The Settings screen in the app edits the same file through the `Configuration`, `SaveConfiguration`, `SaveSecret`, `SaveTypeSafeKey`, and `DeleteSecret` bindings. Secrets and the TypeSafe key are also `*pkg/engine.Local` methods (`SaveSecret`, `DeleteSecret`, `RemoveSecretDeclaration`, `SaveTypeSafeKey`), so a program embedding the engine can set them without the window; none returns a value. Saving validates the file, writes it, reloads the effective configuration, and brings the projects in line with its repositories ([Projects](#projects)). Secret fields show only whether a value is available and where it came from. Changes apply to new runs; runs already in flight keep the runtimes they started with.
