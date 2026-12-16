# strict-code-gates

Require CI checks, linter checks, open task references, test-writer validation, and automatic merge policy.

## When to Use

Use this preset when a repository requires strict code, task, and test-writer gates before merge.

## Required Apps

- `test-writer`

## What It Configures

- Enables `gates.ci_required`, `gates.linter_required`, and `gates.task_required`.
- Sets `gates.max_review_rejections` to `3`.
- Sets `gates.merge_policy` to `"auto"`.
- Adds `test-writer` to `gates.reviewers`.
- Configures `test-writer-run` (`implement` / `before`) and `test-writer-verify` (`implement` / `after`) hooks.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 2,
  "kind": "repo",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "strict-code-gates" }
  ],
  "forge": {
    "repo": "acme/demo"
  }
}
```
