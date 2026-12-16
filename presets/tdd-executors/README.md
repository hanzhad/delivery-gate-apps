# tdd-executors

Enforce `[test-writer] ` test-first workflows and `EXECUTORS` pull request contract blocks.

## When to Use

Use this preset when a repository requires `[test-writer] ` commit separation and `EXECUTORS` metadata before merge.

## Required Apps

- `test-writer`
- `executors`

## What It Configures

- Enables `apps.test-writer` with `run` before `implement` and `verify` after `implement`.
- Enables `apps.executors` with `validate` before `gate_evaluate`.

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
    { "app": "official", "name": "tdd-executors" }
  ]
}
```
