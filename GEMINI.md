# Inkuna contributor guide

Inkuna's conventions live in `.inkuna/`, the same directory Inkuna reads for any project, so one set of rules governs every agent: Gemini and Antigravity through this file, Claude Code through `CLAUDE.md`, Codex and other tools through `AGENTS.md`, and Inkuna's own workers through the `conventions` skill that `.inkuna/rules.yaml` attaches to every agent step. Before changing anything, read `.inkuna/skills/conventions/SKILL.md` if it was not already included below. Change the conventions there; do not copy them into this file.

@[conventions](.inkuna/skills/conventions/SKILL.md)

Task-specific skills live beside it in `.inkuna/skills/`. Read the one that matches the change:

- `inkuna-branch` for creating a branch and worktree
- `design-docs` for docs in `docs/`
- `wails-frontend` for the React view and Wails bindings
- `sqlite-migrations` for schema changes

`docs/inkuna-directory.md` explains how `.inkuna/` (rules, agents, and skills) is laid out.
