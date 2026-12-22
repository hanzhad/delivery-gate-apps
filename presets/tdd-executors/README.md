# tdd-executors

Enforce `[test-writer] ` test-first workflows before implementation.

## When to Use

Use this preset when a repository requires `[test-writer] ` commit separation before merge.

## Required Apps

- `test-writer`

## What It Configures

- Enables `apps.test-writer` as a reviewer.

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
