# agent-devcontainers-orchestrator

Use `agent-devcontainers-orchestrator_mcp` (`agent-devcontainers-orchestrator-mcp`) for file edits, commits, pushes, and mutating tests in isolated container slots.

## Canonical MCP Workflow

1. Pass `project` as an `owner/repo` slug instead of a local path whenever possible.
2. Read `@main` via `slot_read`, `slot_glob`, `slot_grep`, or `slot_diff`; the daemon auto-clones and fetches `owner/repo`.
3. Call `project_clone(repo="owner/repo")` to pre-warm or refresh a mirror in `ado-projects:/projects`.
4. Call `acquire(project="owner/repo")` to lease a slot for file edits, commits, pushes, and mutating tests; omit `project` only with `inline_json` sandboxes.
5. Edit via `slot_read`/`slot_edit`/`slot_write`/`slot_put` and run mutating commands via `slot_exec` in the same MCP session (`lease_token` stays in MCP memory).
6. Never log, print, read, or pass `lease_token`, `orchestrator.sock`, `/state/leases/`, `/state/signing/`, `/state/auth/`, or `agent.env`.
7. Prefer `gh pr update-branch <PR> --rebase` for branch updates; otherwise commit and push inside the slot, then call `park` or `release` before stopping.

## `holder`, Config, and Credentials

- Omit `holder` or pass your session ID; empty `holder`, `holder == session_id`, and generic placeholders (`agent`, `worker`, `coordinator`, `subagent`, `user`, `default`, `owner`, `main`, `assistant`) rewrite to the root session ID, while explicit foreign IDs fail.
- Use `config_source` `"auto"` (default: local `.devcontainer/`, else remote), `"local"`, or `"remote"`, or `inline_json`.
- Keep `devcontainer_files` `<= 256` files and `<= 1 MiB` total without symlinks, absolute/`..` paths, or `.env`/`*.env`/`.env.*`/`*.pem`/`*.key`.
- Configure forge and signing credentials via daemon `profiles.json` and `agent.env`, never in `devcontainer_files`.
- On `ERR_DEVCONTAINER_MISSING`, add `.devcontainer/devcontainer.json`, run `init`, or pass `inline_json` or `devcontainer_files`.
- On `ERR_RAM_LOCKED`, instruct the owner to run `devcontainer-orchestrator auth-unlock --key <key>`.
