# starter

`starter` is a neutral reference app for the `delivery-gate` v3 JSON-over-stdio protocol (`api_version: 1`).

## Provides

- `hooks`: `action.describe` and `action.run` (`echo`, `check`).

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `echo` | `true` | `false` | Return hook stage, timing, and event metadata. |
| `check` | `true` | `false` | Scan added diff lines for `forbidden_substrings`. |

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `forbidden_substrings` | `string[]` | `[]` | Substrings that fail the `check` action when found in added lines. |
| `require_clean` | `boolean` | `false` | Return `tighten` (`FIX_FINDINGS`) when `check` finds matches. |

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "starter": {
      "hooks": [
        {
          "id": "starter-check",
          "stage": "gate_evaluate",
          "when": "before",
          "mode": "sync",
          "action": "check",
          "options": {
            "forbidden_substrings": ["DO_NOT_COMMIT"],
            "require_clean": true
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
python3 apps/starter/starter.py --stdio
```

2. Send `initialize`, `action.describe`, `action.run`, and `shutdown` NDJSON frames on `stdin`.
