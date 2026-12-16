---
name: agent-devcontainers-orchestrator
description: >-
  Acquire, edit, test, and release isolated container slots through
  agent-devcontainers-orchestrator-mcp using owner/repo slugs, config_source,
  and session-bound holder rules.
---

# Container Slot Delivery Workflow

Run all repository reads, edits, builds, and tests through `agent-devcontainers-orchestrator-mcp`.

1. Use `owner/repo` as `project` on remote transports (`docker`, `wsl`, `ssh`).
2. Inspect `@main` with `slot_read`, `slot_glob`, `slot_grep`, or `slot_diff`, or pre-warm with `project_clone(repo="owner/repo")`.
3. Call `acquire(project="owner/repo")` and omit `holder` (or pass your session ID).
4. Set `config_source` (`"auto"`, `"local"`, `"remote"`), `inline_json`, or `devcontainer_files` (`<= 256` files, `<= 1 MiB`, no secrets or symlinks).
5. On `ERR_DEVCONTAINER_MISSING`, add `.devcontainer/devcontainer.json`, run `init`, or pass `inline_json` or `devcontainer_files`.
6. On `ERR_RAM_LOCKED`, ask the owner to run `devcontainer-orchestrator auth-unlock --key <key>`.
7. Edit with `slot_write`/`slot_edit`/`slot_put`, test with `slot_exec`, commit and push, then call `park` or `release`.
