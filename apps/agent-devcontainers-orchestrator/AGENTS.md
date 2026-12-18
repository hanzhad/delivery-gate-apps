# agent-devcontainers-orchestrator

Use `agent-devcontainers-orchestrator_mcp` (or the `ado` / `devcontainer-orchestrator` CLI inside `/swarm` workers where `call_mcp_tool` is absent) for file edits, commits, pushes, and mutating tests in isolated container slots.

## Canonical MCP and `/swarm` CLI Workflow

1. Pass `project` as an `owner/repo` slug instead of a local path whenever possible.
2. Read `@main` via `read`, `glob`, `grep`, or `diff` (or `ado read`/`glob`/`grep`/`diff` in `/swarm`); the daemon auto-clones and fetches `owner/repo`.
3. Call `project_clone(repo="owner/repo")` (or `ado project clone owner/repo`) to pre-warm or refresh a mirror in `ado-projects:/projects`.
4. Call `acquire(project="owner/repo")` (or `ado acquire --project owner/repo`) to lease a slot for file edits, commits, pushes, and mutating tests; omit `project` only with `inline_json` sandboxes.
5. Edit via `read`/`edit`/`write`/`put` and run mutating commands via `exec` in the same session; `/swarm` workers use `ado write|edit|put|exec` with guard-injected `--session <sid>`, while coordinators never run `write`/`edit`/`put`.
6. Never log, print, read, or pass `lease_token`, `orchestrator.sock`, `/state/leases/`, `/state/signing/`, `/state/auth/`, or `agent.env`.
7. Prefer `gh pr update-branch <PR> --rebase` for branch updates; otherwise commit and push inside the slot, then call `park` or `release` before stopping.

## `holder`, Config, and Credentials

- Omit `holder` or pass your session ID; empty `holder`, `holder == session_id`, and generic placeholders (`agent`, `worker`, `coordinator`, `subagent`, `user`, `default`, `owner`, `main`, `assistant`) rewrite to the root session ID, while explicit foreign IDs fail.
- Use `config_source` `"auto"` (default: local `.devcontainer/`, else remote), `"local"`, or `"remote"`, or `inline_json`.
- Keep `devcontainer_files` `<= 256` files and `<= 1 MiB` total without symlinks, absolute/`..` paths, or `.env`/`*.env`/`.env.*`/`*.pem`/`*.key`.
- Configure forge and signing credentials via daemon `profiles.json` and `agent.env`, never in `devcontainer_files`.
- On `ERR_DEVCONTAINER_MISSING`, add `.devcontainer/devcontainer.json`, run `init`, or pass `inline_json` or `devcontainer_files`.
- On `ERR_RAM_LOCKED`, instruct the owner to run `devcontainer-orchestrator auth-unlock --key <key>`.
