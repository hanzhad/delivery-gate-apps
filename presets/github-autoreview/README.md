# github-autoreview

Require auto-review and human approval while excluding automated review body markers.

## When to Use

Use this preset when pull requests require both `auto-review` and a human approval on GitHub.

## Required Apps

- `auto-review`
- `human-approval`

## What It Configures

- Enables `apps.auto-review`.
- Enables `apps.human-approval` with `exclude_body_markers` for automated review comments.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "github-autoreview" }
  ]
}
```
