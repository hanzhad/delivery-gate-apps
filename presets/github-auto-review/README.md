# github-auto-review

Require automated review on GitHub pull requests without human approval.

## When to Use

Use this preset when pull requests require `github-default` gates and `auto-review` without human approval.

## Required Apps

- `github`
- `check-run`
- `pr-policy`
- `auto-review`

## What It Configures

- Inherits `official/github-default`.
- Enables `apps.auto-review`.
- Adds a `docs-only` path rule for `*.md`, `**/*.md`, and `docs/**` setting `apps.auto-review.allow_skipped_low_risk` to `true`.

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
    { "app": "official", "name": "github-auto-review" }
  ]
}
```
