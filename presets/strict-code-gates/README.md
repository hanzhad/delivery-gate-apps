# strict-code-gates

Require CI checks, linter checks, diff budgets, policy enforcement, and test-writer validation.

## When to Use

Use this preset when a repository requires strict CI, lint, size budget, merge policy, and test-writer gates before merge. Add a `tracker` app such as `github-issues` or `linear` when open issue references are also required.

## Required Apps

- `check-run`
- `diff-budget`
- `pr-policy`
- `test-writer`

## What It Configures

- Enables `apps.ci` (`check-run` with `require_ci: true`) and `apps.lint` (`check-run` with `require_lint: true`).
- Enables `apps.diff-budget` for vertical-slice size limits.
- Enables `apps.pr-policy` with `merge_policy: "auto"` and `max_review_rejections: 3`.
- Enables `apps.test-writer` with `test-writer-run` (`implement` / `before`) and `test-writer-verify` (`implement` / `after`) hooks.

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
    { "app": "official", "name": "strict-code-gates" }
  ]
}
```
