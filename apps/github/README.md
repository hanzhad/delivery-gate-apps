# github

`github` implements `ForgePort` and `gh` CLI `guard` rules.

## Provides

- `forge`: `forge.fetch_pr_snapshot`, `forge.find_open_prs_by_head`, `forge.compare_commits`, `forge.ensure_remote_branch`, `forge.create_pr`, `forge.assign_pr`, `forge.post_comment`, `forge.current_actor`, `forge.approve_pr`, `forge.squash_merge`.
- `guard`: `guard.eval` (`gh` CLI guard policy and `.github/workflows/**` protection).

## Prerequisites

- Install and authenticate the `gh` CLI (`gh auth status`).
- Use Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `approve_on_merge` | `boolean` | `false` | Approve pull requests automatically before merge when required. |
| `protect_workflows` | `boolean` | `false` | Protect `.github/workflows/**` with owner confirmation. |
| `gh_guard` | `object` | `{...}` | Override verdicts (`allow`, `ask`, `deny`) for `gh` subcommands. |

## Configuration Example

```json
{
  "version": 3,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "apps": {
    "github": {
      "approve_on_merge": true,
      "protect_workflows": true
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/github/github_app.py --stdio
```

2. Send `initialize`, `forge.*`, `guard.eval`, and `shutdown` NDJSON frames on `stdin`.
