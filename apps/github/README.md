# github

`github` implements `ForgePort`, `TrackerPort` (via the `github-issues` alias), and `gh` CLI `guard` rules.

## Provides

- `forge`: `forge.fetch_pr_snapshot`, `forge.find_open_prs_by_head`, `forge.compare_commits`, `forge.ensure_remote_branch`, `forge.create_pr`, `forge.post_comment`, `forge.current_actor`, `forge.approve_pr`, `forge.squash_merge`.
- `tracker` (`github-issues`): `tracker.extract_refs`, `tracker.validate_open`, `tracker.ensure_plan_tickets`.
- `guard`: `guard.eval` (`gh` CLI guard policy and `.github/workflows/**` protection).

## Prerequisites

- `gh` CLI installed and authenticated (`gh auth status`).
- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `approve_on_merge` | `boolean` | `false` | Approve pull requests automatically before merge when required. |
| `protect_workflows` | `boolean` | `true` | Protect `.github/workflows/**` with owner confirmation. |
| `gh_guard` | `object` | `{...}` | Override verdicts (`allow`, `ask`, `deny`) for `gh` subcommands. |
| `repos` | `string[]` | `[]` | Allowed `owner/repo` slugs for `github-issues` references. |

## Configuration Example

```json
{
  "version": 2,
  "forge": {
    "kind": "github",
    "repo": "acme/demo",
    "default_branch": "main",
    "approve_on_merge": true,
    "protect_workflows": true
  },
  "trackers": [
    {
      "kind": "github-issues",
      "repos": ["acme/demo"]
    }
  ]
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/github/github_app.py --stdio
```

2. Send `initialize`, `forge.*`, `tracker.*`, `guard.eval`, and `shutdown` NDJSON frames on `stdin`.
