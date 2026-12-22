# github-human-review

Requires at least one human pull request approval in addition to default GitHub checks.

## Why It Helps

Ensures a person reviews the latest commit before changes merge into your default branch.

## What It Installs

- Inherits `github-default` (`github`, `check-run`, `pr-policy`).
- `human-approval`: counts approving reviews from non-bot users on the current commit.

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
    { "app": "official", "name": "github-human-review" }
  ]
}
```
