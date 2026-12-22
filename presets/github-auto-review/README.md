# github-auto-review

Adds automated pull request review checks to the default GitHub merge gate.

## Why It Helps

Lets trusted review bots approve pull requests without blocking on manual human sign-off. Low-risk documentation updates can pass when review checks are skipped.

## What It Installs

- Inherits `github-default` (`github`, `check-run`, `pr-policy`).
- `auto-review`: verifies automated review approvals or trusted check runs.

## Configuration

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
