# github-reviewers

Require passing check runs and human approval on GitHub pull requests.

## When to Use

Use this preset when pull requests require GitHub check runs and at least one human approval.

## Required Apps

- `check-run`
- `human-approval`

## What It Configures

- Adds `check-run` to `gates.reviewers`.
- Adds `human-approval` to `gates.reviewers`.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 2,
  "kind": "repo",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "github-reviewers" }
  ],
  "forge": {
    "repo": "acme/demo"
  }
}
```
