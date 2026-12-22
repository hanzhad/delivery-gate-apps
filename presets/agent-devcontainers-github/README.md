# agent-devcontainers-github

Runs repository work inside isolated devcontainer slots and merges pull requests on GitHub.

## Why It Helps

Keeps edits, builds, and tests off your host machine while connecting pull request checks to GitHub. Documentation-only changes skip code checks automatically.

## What It Installs

- `agent-devcontainers-orchestrator`: isolated container slots and command guards.
- `github`: GitHub pull request integration and workflow-file protection.

## Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "agent-devcontainers-github" }
  ]
}
```
