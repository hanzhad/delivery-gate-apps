# auto-review

`auto-review` implements `ReviewerPort` by checking `auto-review list|status --json` and pull request review markers.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.

## Prerequisites

- `auto-review` installed locally, inside WSL, or on a reachable SSH host.
- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `trusted_logins` | `string[]` | repo owner | GitHub logins trusted to post review markers. |
| `harness` | `string` | active harness | Specific harness entry checked for `fault` state. |
| `ssh_target` | `string` | from workspace | Host (`local`, `wsl`, or SSH target) running `auto-review`. |

## Configuration Example

```json
{
  "version": 2,
  "gates": {
    "reviewers": [
      {
        "kind": "auto-review"
      },
      {
        "kind": "human-approval",
        "exclude_body_markers": [
          "<!-- auto-review:",
          "Automated review. Not an approval."
        ]
      }
    ]
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/auto-review/auto_review.py --stdio
```

2. Send `initialize`, `reviewer.*`, and `shutdown` NDJSON frames on `stdin`.
