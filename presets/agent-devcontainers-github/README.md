# agent-devcontainers-github

Configure agent-devcontainers-orchestrator workspaces with GitHub forge and docs-only path relaxation.

## When to Use

Use this preset when repositories run inside `agent-devcontainers-orchestrator` container slots and merge pull requests on GitHub.

## Required Apps

- `agent-devcontainers-orchestrator`
- `github`

## What It Configures

- Sets `workspace.kind` to `agent-devcontainers-orchestrator`.
- Sets `forge.kind` to `github` with `default_branch` set to `main` and `approve_on_merge` enabled.
- Adds a `docs-only` path rule for `*.md`, `**/*.md`, and `docs/**` that relaxes code gates.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 2,
  "kind": "repo",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" }
  ],
  "forge": {
    "repo": "acme/demo"
  }
}
```
