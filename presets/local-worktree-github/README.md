# local-worktree-github

Configure local-worktree workspaces with GitHub forge and docs-only path relaxation.

## When to Use

Use this preset when repositories run in local `git worktree` checkouts and merge pull requests on GitHub.

## Required Apps

- `local-worktree`
- `github`

## What It Configures

- Enables `apps.local-worktree` (`workspace` and `guard`).
- Enables `apps.github` (`forge` and `guard`) with `approve_on_merge` set to `true`.
- Adds a `docs-only` path rule for `*.md`, `**/*.md`, and `docs/**` that disables `ci`, `lint`, `test-writer`, `executors`, and `roles.tracker`.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "local-worktree-github" }
  ]
}
```
