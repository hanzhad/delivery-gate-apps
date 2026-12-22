# github-strict

Combines GitHub CI checks, small pull request slicing, diff limits, and test-first verification.

## Why It Helps

Keeps pull requests focused, small, and tested before they reach review or merge.

## What It Installs

- Inherits `github-default` (`github`, `check-run`, `pr-policy`).
- Inherits `pr-slicing` (`pr-slicing`, `diff-budget`).
- `test-writer`: requires test-first commits and intact assertions.

## Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "github-strict" }
  ]
}
```
