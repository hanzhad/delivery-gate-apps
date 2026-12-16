# agent-devcontainers-github

Configure agent-devcontainers workspaces with GitHub forge, gh_guard rules, and docs-only path relaxation.

## When to Use

Use this preset when repositories run inside `agent-devcontainers` slots and merge pull requests on GitHub.

## Required Apps

- `agent-devcontainers` (alias of `dev-slots`)
- `github`

## What It Configures

- Sets `workspace.kind` to `agent-devcontainers`.
- Sets `forge.kind` to `github` with `default_branch` set to `main` and `approve_on_merge` enabled.
- Applies `gh_guard` rules (`ask` for interactive PR mutations, `allow` for slot PR creation).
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
