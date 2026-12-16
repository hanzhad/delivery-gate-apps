# local-worktree-github

Configure local-worktree workspaces with GitHub forge and docs-only path relaxation.

## When to Use

Use this preset when repositories run in local `git worktree` checkouts and merge pull requests on GitHub.

## Required Apps

- `local-worktree`
- `github`

## What It Configures

- Sets `workspace.kind` to `local-worktree`.
- Sets `forge.kind` to `github` with `default_branch` set to `main` and `approve_on_merge` enabled.
- Adds a `docs-only` path rule for `*.md`, `**/*.md`, and `docs/**` that relaxes code gates.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 2,
  "kind": "repo",
  "presets": [
    { "app": "official", "name": "local-worktree-github" }
  ],
  "forge": {
    "repo": "acme/demo"
  }
}
```
