# github-default

Sets up essential CI checks, lint checks, protected-branch push guards, and merge policies for GitHub repositories.

## Why It Helps

Prevents broken builds, direct pushes to protected branches, or policy violations from merging while keeping setup minimal.

## What It Installs

- `github`: GitHub pull request integration and `gh` CLI safety rules.
- `git-push-guard`: blocks direct pushes to the default branch and protected branch globs.
- `check-run`: requires passing CI and lint checks.
- `pr-policy`: enforces merge policies, workflow path protection (`.github/workflows/**`), and review rejection limits.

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
