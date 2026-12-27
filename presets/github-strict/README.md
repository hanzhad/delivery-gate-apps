# github-strict

> **Deprecated:** Prefer composing `official/github-default` with the forge-agnostic `official/strict-gates` preset directly.

Combines GitHub CI checks, small pull request slicing, diff limits, and test-first verification.

## Why It Helps

Keeps pull requests focused, small, and tested before they reach review or merge.

## What It Installs

- Inherits `github-default` (`github`, `git-push-guard`, `check-run`, `pr-policy`).
- Inherits `pr-slicing` (`pr-slicing`, `diff-budget`).
- `pr-policy`: enforces `max_review_rejections: 3`.
- `test-writer`: requires test-first commits and intact assertions.

## Configuration

Prefer composing `github-default` and `strict-gates` in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "github-default" },
    { "app": "official", "name": "strict-gates" }
  ]
}
```
