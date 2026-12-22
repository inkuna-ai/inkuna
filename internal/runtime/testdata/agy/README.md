# Antigravity CLI captures

Runs of Google's Antigravity CLI (`agy`) in headless mode, kept as test data for its runtime adapter (#220). Each `.jsonl` file is what a run wrote to stdout with `--output-format stream-json`, one event per line. The `.stderr` file beside it is what the same run wrote to stderr, often nothing. `TestTheAgyCapturesAreWholeRuns` checks that each capture parses and ends in its `result` event.

## How they were made

- **Version:** `agy` 1.6.2, captured on 2026-12-22.
- **macOS** (`macos-*`): macOS on Apple silicon, signed in with a Google account. `HOME` pointed at a scratch directory, so the person's own settings, permission rules, and MCP servers were left out. Sign-in still worked because that directory held a link to `~/Library/Keychains` and an empty `.gemini/antigravity-unified-session` file. Without both, a run waits 60 seconds for a browser sign-in and fails.
- **Linux** (`linux-*`): Debian 12 on arm64 in Docker, run with `--init`, signed in with a Google account through `agy login --no-browser`. With no keyring, the token is saved in `~/.gemini/antigravity-cli/antigravity-oauth-token-unified`. `linux-api-key` used an API key instead: `GEMINI_API_KEY` set and `--settings '{"modelProvider":"gemini"}'`.
- **How every run started:** no terminal, stdin from `/dev/null`, stdout and stderr each sent to a file, from a git repository holding one file, `notes.txt`.
- **Common flags:** each run used `agy -p PROMPT --output-format stream-json --model gemini-4-carbon-low`. The exception is `linux-api-key`, which used `gemini-3.8-flash-low`; an API key has its own model list.
- **Paths:** the macOS working directory is written as `/tmp/agy-spike/work`, its scratch home as `/tmp/agy-spike/home`, and the directory outside it as `/tmp/agy-spike/outside`. The real paths named the person. In `macos-denied-by-rule`, the reply streamed the path in pieces, so each reply's `text_delta` events were joined into one before the path was replaced. Linux paths are the container's own, under `/home/tester`.

`READ_ONLY` and `WORKTREE` below are the `--settings` objects for a read-only step and a step that writes only in its worktree:

```text
READ_ONLY = {"permissions": {"deny": ["write_file(*)", "command(*)", "mcp(*)", "read_url(*)", "execute_url(*)", "download_url(*)"]}}
WORKTREE  = {"agentMode": "accept-edits", "permissions": {"allow": ["write_file(<working directory>)"], "deny": ["command(*)", "mcp(*)", "read_url(*)", "execute_url(*)", "download_url(*)"]}}
```

## The captures

| Capture | Extra flags | What it shows |
| -- | -- | -- |
| `*-success` | none | One reply, no tools. Exit 0, `status: SUCCESS`. |
| `*-tool-call` | none | A `read_file` tool step: `ACTIVE`, then `DONE` with its `output`. |
| `macos-write` | `--settings WORKTREE` | A `write_file` inside the worktree, allowed. |
| `*-denied-by-rule` | `--settings READ_ONLY` | A write a deny rule refuses. The tool step ends `ERROR` with `TOOL_ERROR … Matches user-configured deny rule`, naming the tool and target. Nothing goes to stderr. Exit 0, `SUCCESS`. |
| `*-soft-denied` | `--settings WORKTREE` | A write outside the worktree, which would need approval a headless run cannot get. The tool step ends `ERROR`, and `result.denied_actions` lists `write_file`. stderr says which permission was denied, but not the target, because the run produced no reply. Exit 0, `SUCCESS`. |
| `linux-command-soft-denied` | none | A shell command on Linux, where Docker leaves no sandbox for it. It is `unsandboxed`, so it needs approval and is soft-denied; `denied_actions` lists `command`. On macOS the same command runs in agy's sandbox without a rule. |
| `macos-unknown-model` | `--model gemini-does-not-exist` | Only a `result`: `ERROR`, `finished_reason: error`, no conversation. Exit 1. |
| `macos-unknown-conversation` | `--conversation 00000000-…` | Only a `result`: `ERROR`. Exit 1. |
| `*-print-timeout` | `--print-timeout 10s` (Linux also allows `command(sleep)`) | A turn cut off at the limit: `ERROR`, `finished_reason: print_timeout`, partial response. Exit 3. |
| `*-interrupted` | as print-timeout, without the limit | SIGTERM about 10 seconds in, while a command runs. `ERROR` with `error: interrupted`. Exit 1 within a second; the command it started is gone. |
| `macos-resumed` | `--conversation <the macos-success conversation>` | A second turn of an earlier conversation. `num_turns: 2`, and `duration_seconds` counts from the conversation's start. |
| `linux-api-key` | API key, as above | A reply through the Gemini API instead of an account. |

## Not captured

- **Rate-limit retries.** With a free API key, a run that hits the API's rate limit writes one `step_update` with `step_type: error_message` per retry, with no text. It then answers normally, minutes later. One such run went 5 minutes without writing anything. These runs were not kept.
- **Windows.** No Windows run has been captured.
