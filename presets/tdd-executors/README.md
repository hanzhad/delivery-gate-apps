# tdd-executors

Enforce `[test-writer] ` test-first workflows and `EXECUTORS` pull request contract blocks.

## When to Use

Use this preset when a repository requires `[test-writer] ` commit separation and `EXECUTORS` metadata before merge.

## Required Apps

- `test-writer`
- `executors`

## What It Configures

- Adds `test-writer` and `executors` to `gates.reviewers`.
- Runs `test-writer:run` before `implement` and `test-writer:verify` after `implement`.
- Runs `executors:validate` before `gate_evaluate`.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 2,
  "kind": "repo",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "tdd-executors" }
  ],
  "forge": {
    "repo": "acme/demo"
  }
}
```
