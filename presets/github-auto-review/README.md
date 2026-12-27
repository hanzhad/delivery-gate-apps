# github-auto-review

> **Deprecated:** Prefer composing `official/github-default` with the forge-agnostic `official/auto-review` preset directly.

Adds automated pull request review checks to the default GitHub merge gate.

## Why It Helps

Lets trusted review bots approve pull requests without blocking on manual human sign-off.

## What It Installs

- Inherits `github-default` (`github`, `git-push-guard`, `check-run`, `pr-policy`).
- Inherits `auto-review` (`auto-review` with `allow_neutral: true`).

## Configuration

Prefer composing `github-default` and `auto-review` in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" },
    { "app": "official", "name": "github-default" },
    { "app": "official", "name": "auto-review" }
  ]
}
```
