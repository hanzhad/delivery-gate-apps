# executors

`executors` implements `ReviewerPort` and `hooks` to require a non-empty `EXECUTORS` block in pull request bodies.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.
- `hooks`: `action.describe`, `action.run` (`validate`).

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `docs_only` | `boolean` | `false` | Skip validation for documentation-only pull requests. |

## Configuration Example

```json
{
  "version": 2,
  "gates": {
    "reviewers": [
      {
        "kind": "executors"
      }
    ]
  },
  "hooks": [
    {
      "id": "executors-validate",
      "stage": "gate_evaluate",
      "when": "before",
      "mode": "sync",
      "app": "executors",
      "action": "validate"
    }
  ]
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/executors/executors_app.py --stdio
```

2. Send `initialize`, `reviewer.*` or `action.*`, and `shutdown` NDJSON frames on `stdin`.
