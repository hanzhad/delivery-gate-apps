# github-reviewers

Require passing check runs and human approval on GitHub pull requests.

## When to Use

Use this preset when pull requests require GitHub check runs and at least one human approval.

## Required Apps

- `check-run`
- `human-approval`

## What It Configures

- Enables `apps.ci` (`check-run` with `require_ci: true`) and `apps.lint` (`check-run` with `require_lint: true`).
- Enables `apps.human-approval`.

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
    { "app": "official", "name": "github-reviewers" }
  ]
}
```
