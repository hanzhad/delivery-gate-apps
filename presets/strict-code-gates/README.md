# strict-code-gates

Require CI checks, linter checks, open task references, and test-writer validation.

## When to Use

Use this preset when a repository requires strict code, task, and test gates before merge.

## Required Apps

None. Combine this preset with a workspace and forge preset.

## What It Configures

- Enables `gates.ci_required`.
- Enables `gates.linter_required`.
- Enables `gates.task_required`.
- Enables `gates.test_agent_required`.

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
