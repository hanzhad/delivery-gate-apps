# pr-slicing

Compose single-domain pull request slicing guidance with automated vertical-slice volume enforcement.

## When to Use

Use this preset when a repository wants agents to plan one-domain vertical slices and enforce line and byte budgets on every pull request.

## Required Apps

- `pr-slicing`
- `diff-budget`

## What It Configures

- Enables `apps.pr-slicing` to provide single-domain slicing rules and workflow guidance.
- Enables `apps.diff-budget` to enforce production, test, and zero-bucket diff size limits.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "pr-slicing" }
  ]
}
```
