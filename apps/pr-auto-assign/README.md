# pr-auto-assign

`pr-auto-assign` assigns configured pull request assignees after `open_pr` via the `gh` CLI.

## Provides

- `hooks`: `action.describe` and `action.run` (`assign`).

## Prerequisites

- `gh` CLI installed and authenticated.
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
- Run `gh pr edit <pr_number> --repo <repo> --add-assignee <assignees>`.
- Return `continue` (`"assigned"`) when the command exits with status `0`.
- Return `tighten` with `BLOCKED_INFRA` (`exit_code: 7`) when the command fails or raises `OSError`.

## Configuration Example

```json
{
  "version": 2,
  "hooks": [
    {
      "id": "pr-auto-assign",
      "stage": "open_pr",
      "when": "after",
      "mode": "sync",
      "app": "pr-auto-assign",
      "action": "assign",
      "options": {
        "assignees": [
          "octocat"
        ]
      }
    }
  ]
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/pr-auto-assign/pr_auto_assign.py --stdio
```

2. Send `initialize`, `action.describe`, `action.run`, and `shutdown` NDJSON frames on `stdin`.
