# self-review

`self-review` provides a read-only hook action that scans unified diffs for debug leftovers, empty assertions, and file-count limits.

## Provides

- `hooks`: `action.describe` and `action.run` (`run`).

## Prerequisites

- `git >= 2.25` when `diff_text` and `event.pr.changed_files` are omitted.
- Python 3.10+ (when running from source) or the standalone binary.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `run` | `true` | `false` | Scan `diff_text`, `pr.changed_files`, or `git diff` output for findings. |

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `diff_ref` | `string` | `origin/<base_branch>` | Base ref used when running `git diff`. |
| `require_clean` | `boolean` | `true` | Return `tighten` (`FIX_FINDINGS`) when findings exist. |
| `max_files` | `integer` | `null` | Report a finding when changed files exceed this limit. |
| `ignore_paths` | `string[]` | `[]` | Glob patterns for paths excluded from self-review scanning. |
| `disabled_rules` | `string[]` | `[]` | Rule IDs (`debug_leftover`, `empty_assertion`, `max_files`) to disable. |

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "self-review": {
      "hooks": [
        {
          "id": "self-review",
          "stage": "gate_evaluate",
          "when": "before",
          "mode": "sync",
          "action": "run",
          "options": {
            "require_clean": true,
            "max_files": 25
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
python3 apps/self-review/self_review.py --stdio
```

2. Send `initialize`, `action.describe`, `action.run`, and `shutdown` NDJSON frames on `stdin`.
