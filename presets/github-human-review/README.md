# github-human-review

> **Deprecated:** Prefer composing `official/github-default` with the forge-agnostic `official/human-review` preset directly.

Requires at least one human pull request approval in addition to default GitHub checks.

## Why It Helps

Ensures a person reviews the latest commit before changes merge into your default branch.

## What It Installs

- Inherits `github-default` (`github`, `git-push-guard`, `check-run`, `pr-policy`).
- Inherits `human-review` (`human-approval`).

## Configuration

Prefer composing `github-default` and `human-review` in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "github-default" },
    { "app": "official", "name": "human-review" }
  ]
}
```
