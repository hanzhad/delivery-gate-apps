# github-default

Sets up essential CI checks, lint checks, and merge policies for GitHub repositories.

## Why It Helps

Prevents broken builds or policy violations from merging while keeping setup minimal.

## What It Installs

- `github`: GitHub pull request integration and CLI safety rules.
- `check-run`: requires passing CI and lint checks.
- `pr-policy`: enforces merge policies, protected paths, and review rejection limits.

## Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "github-default" }
  ]
}
```
