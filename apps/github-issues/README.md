# github-issues

`github-issues` implements `TrackerPort` for GitHub Issues via the `gh` CLI.

## Provides

- `tracker`: `tracker.health`, `tracker.extract_refs`, `tracker.validate_open`, `tracker.ensure_plan_tickets` (capability `plan_sync`).

## Prerequisites

- Install and authenticate the `gh` CLI (`gh auth status`).
- Use Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `repos` | `string[]` | `[repo]` | Allowed `owner/repo` slugs for GitHub issue references. |
| `required` | `boolean` | `true` | Require at least one valid open GitHub issue reference. |

## Configuration Example

```json
{
  "version": 3,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "apps": {
    "github-issues": {
      "repos": ["acme/demo"],
      "required": true
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/github-issues/github_issues_app.py --stdio
```

2. Send `initialize`, `tracker.*`, and `shutdown` NDJSON frames on `stdin`.
