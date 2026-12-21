# check-run

`check-run` implements `ReviewerPort` by evaluating pull request check runs, job steps, CI requirements, and lint checks.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker` (`priority: 20`).

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `require_ci` | `boolean` | `false` | Require at least one successful check run and zero failing or pending checks. |
| `require_lint` | `boolean` | `false` | Require a passing lint check run or job step. |
| `lint_check` | `string \| null` | `null` | Explicit check or step name matched for lint evaluation. |
| `allow_commit_status` | `boolean` | `false` | Include commit statuses alongside check runs. |
| `names` | `string[]` | unset | Required check-run or step names. |
| `name` | `string` | unset | Single required check-run or step name. |
| `exclude_names` | `string[]` | unset | Case-insensitive check-run names excluded from evaluation. |

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "ci": {
      "app": "check-run",
      "require_ci": true
    },
    "lint": {
      "app": "check-run",
      "require_lint": true,
      "lint_check": "lint"
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/check-run/check_run.py --stdio
```

2. Send `initialize`, `reviewer.*`, and `shutdown` NDJSON frames on `stdin`.
