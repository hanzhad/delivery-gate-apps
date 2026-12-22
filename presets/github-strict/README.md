# github-strict

Require GitHub defaults, pull request slicing, diff budgets, and test-writer validation.

## When to Use

Use this preset when a repository requires strict CI, lint, slicing, size budget, merge policy, and test-writer gates before merge.

## Required Apps

- `github`
- `check-run`
- `pr-policy`
- `pr-slicing`
- `diff-budget`
- `test-writer`

## What It Configures

- Inherits `official/github-default` and `official/pr-slicing`.
- Sets `apps.pr-policy.max_review_rejections` to `3`.
- Enables `apps.test-writer` as a reviewer.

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
    { "app": "official", "name": "github-strict" }
  ]
}
```
