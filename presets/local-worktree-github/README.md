# local-worktree-github

Runs repository work in isolated local git worktrees and merges pull requests on GitHub.

## Why It Helps

Separates active edits from your main checkout without requiring containers. Documentation-only changes skip code checks automatically.

## What It Installs

- `local-worktree`: isolated git worktrees and checkout write guards.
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
    { "app": "official", "name": "local-worktree-github" }
  ]
}
```
