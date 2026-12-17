# agent-devcontainers-github

Configure agent-devcontainers-orchestrator workspaces with GitHub forge and docs-only path relaxation.

## When to Use

Use this preset when repositories run inside `agent-devcontainers-orchestrator` container slots and merge pull requests on GitHub.

## Required Apps

- `agent-devcontainers-orchestrator`
- `github`

## What It Configures

- Enables `apps.agent-devcontainers-orchestrator` (`workspace` and `guard`).
- Enables `apps.github` (`forge` and `guard`) with `approve_on_merge` set to `true`.
- Adds a `docs-only` path rule for `*.md`, `**/*.md`, and `docs/**` that disables `ci`, `lint`, `test-writer`, `executors`, and `roles.tracker`.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" }
  ]
}
```
