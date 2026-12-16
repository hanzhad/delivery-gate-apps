# human-approval

`human-approval` implements `ReviewerPort` by counting latest non-bot human pull request reviews.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `min_approvals` | `integer` | `1` | Minimum distinct approving human reviewers. |
| `ignore_bots` | `boolean` | `true` | Ignore reviews with `is_bot` or `[bot]` suffix. |
| `exclude_logins` | `string[]` | `[]` | Additional logins excluded from approval counts. |
| `exclude_body_markers` | `string[]` | `[]` | Body substrings that disqualify automated reviews. |

## Configuration Example

```json
{
  "version": 2,
  "gates": {
    "reviewers": [
      {
        "kind": "human-approval",
        "min_approvals": 1,
        "ignore_bots": true,
        "exclude_body_markers": [
          "<!-- auto-review:"
        ]
      }
    ]
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/human-approval/human_approval.py --stdio
```

2. Send `initialize`, `reviewer.*`, and `shutdown` NDJSON frames on `stdin`.
