# check-run

`check-run` implements `ReviewerPort` by evaluating pull request check-run statuses and conclusions.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `lint_check` | `string` | unset | Check or step name required to pass. |
| `names` | `string[]` | unset | Required check-run names. |
| `name` | `string` | unset | Single required check-run name. |

## Configuration Example

```json
{
  "version": 2,
  "gates": {
    "reviewers": [
      {
        "kind": "check-run",
        "lint_check": "lint"
      }
    ]
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/check-run/check_run.py --stdio
```

2. Send `initialize`, `reviewer.*`, and `shutdown` NDJSON frames on `stdin`.
