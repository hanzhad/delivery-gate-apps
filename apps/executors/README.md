# executors

`executors` implements `ReviewerPort` and `hooks` to require a non-empty `EXECUTORS` block in pull request bodies.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.
- `hooks`: `action.describe`, `action.run` (`validate`).

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Options

No configuration options. Use `path_rules` to disable `executors` on documentation-only pull requests.

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "executors": {
      "hooks": [
        {
          "id": "executors-validate",
          "stage": "gate_evaluate",
          "when": "before",
          "mode": "sync",
          "action": "validate"
        }
      ]
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/executors/executors_app.py --stdio
```

2. Send `initialize`, `reviewer.*` or `action.*`, and `shutdown` NDJSON frames on `stdin`.
