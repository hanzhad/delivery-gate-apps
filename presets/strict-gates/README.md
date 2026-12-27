# strict-gates

Combines forge-agnostic pull request slicing, diff limits, rejection circuit breakers, and test-first verification.

## Why It Helps

Keeps pull requests focused, small, and tested before review or merge on any forge.

## What It Installs

- Inherits `pr-slicing` (`pr-slicing`, `diff-budget`).
- `pr-policy`: enforces `max_review_rejections: 3`.
- `test-writer`: requires test-first commits and intact assertions.

## Configuration

Combine this preset with a forge preset in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "github-default" },
    { "app": "official", "name": "strict-gates" }
  ]
}
```
