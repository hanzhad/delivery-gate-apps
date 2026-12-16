# github-autoreview

Require auto-review and human approval while excluding automated review body markers.

## When to Use

Use this preset when pull requests require both `auto-review` and a human approval on GitHub.

## Required Apps

- `auto-review`

## What It Configures

- Adds `auto-review` to `gates.reviewers`.
- Adds `human-approval` to `gates.reviewers` with `exclude_body_markers` for automated review comments.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 2,
  "kind": "repo",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "github-autoreview" }
  ],
  "forge": {
    "repo": "acme/demo"
  }
}
```
