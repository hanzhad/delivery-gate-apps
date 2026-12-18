---
name: agent-devcontainers-orchestrator
description: >-
  Acquire, edit, test, and release isolated container slots through
  agent-devcontainers-orchestrator_mcp or the ado CLI in /swarm using
  owner/repo slugs, config_source, and session-bound holder rules.
---

# Container Slot Delivery Workflow

Use `agent-devcontainers-orchestrator_mcp` for normal sessions and the `ado` (`devcontainer-orchestrator`) CLI as the canonical interface inside `/swarm` workers where `call_mcp_tool` is absent.

1. Use `owner/repo` as `project` on remote transports (`docker`, `wsl`, `ssh`).
2. Inspect `@main` with `read`, `glob`, `grep`, or `diff` (`ado read|glob|grep|diff` in `/swarm`), or pre-warm with `project_clone(repo="owner/repo")`.
3. Call `acquire(project="owner/repo")` (`ado acquire --project owner/repo` in `/swarm`) for file edits, commits, pushes, or mutating tests, and omit `holder` (or pass your session ID).
4. Set `config_source` (`"auto"`, `"local"`, `"remote"`), `inline_json`, or `devcontainer_files` (`<= 256` files, `<= 1 MiB`, no secrets or symlinks).
5. On `ERR_DEVCONTAINER_MISSING`, add `.devcontainer/devcontainer.json`, run `init`, or pass `inline_json` or `devcontainer_files`.
6. On `ERR_RAM_LOCKED`, ask the owner to run `devcontainer-orchestrator auth-unlock --key <key>`.
7. Prefer `gh pr update-branch <PR> --rebase` to rebase open pull requests; edit with `write`/`edit`/`put`, run mutating tests with `exec`, commit and push, then call `park` or `release`.
