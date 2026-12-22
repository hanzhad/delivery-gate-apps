# github-human-review

Require passing GitHub check runs, merge policy, and human approval.

## When to Use

Use this preset when pull requests require `github-default` gates and at least one human approval.

## Required Apps

- `github`
- `check-run`
- `pr-policy`
- `human-approval`

## What It Configures

- Inherits `official/github-default`.
- Enables `apps.human-approval`.

## Example Configuration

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
