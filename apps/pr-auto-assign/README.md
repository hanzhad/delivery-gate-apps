# pr-auto-assign

`pr-auto-assign` assigns configured pull request assignees after `open_pr` through the host forge adapter (`host.forge_assign`).

## Provides

- `hooks`: `action.describe` and `action.run` (`assign`).

## Prerequisites

- A `delivery-gate` host supporting `host.forge_assign`.
- Python 3.10+ (when running from source) or the standalone binary.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `assign` | `false` | `true` | Add configured assignees to the pull request. |

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `assignees` | `string[]` | `[]` | Pull request assignee usernames to add. |

## Behavior

- Skip assignment and return `continue` (`"skipped"`) when `read_only` is true.
- Skip assignment and return `continue` (`"skipped"`) when `assignees`, `repo`, or `pr_number` is missing.
- Call `host.forge_assign` with `repo`, `pr_number`, and `assignees`.
- Return `continue` (`"assigned"`) when `host.forge_assign` succeeds.
- Return `tighten` with `BLOCKED_INFRA` (`exit_code: 7`) when `host.forge_assign` fails.

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "pr-auto-assign": {
      "hooks": [
        {
          "id": "pr-auto-assign",
          "stage": "open_pr",
          "when": "after",
          "mode": "sync",
          "action": "assign",
          "options": {
            "assignees": [
              "octocat"
            ]
          }
        }
      ]
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/pr-auto-assign/pr_auto_assign.py --stdio
```

2. Send `initialize`, `action.describe`, `action.run`, and `shutdown` NDJSON frames on `stdin`.
