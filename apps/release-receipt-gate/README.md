# release-receipt-gate

`release-receipt-gate` verifies a merge or gate receipt in `$PR_GATE_STATE_DIR/receipts/` (or `gate-receipts/`) before workspace release.

## Provides

- `hooks`: `action.describe` and `action.run` (`verify_receipt`).

## Prerequisites

- None.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `verify_receipt` | `true` | `false` | Verify a merge or gate receipt before workspace release. |

## Behavior

- Return `continue` when a schema `1` receipt with `allow_release: true` matches `repo` and `head_sha`.
- Tighten to `RECEIPT_MISSING` (`exit_code: 3`) when no receipt file exists for `repo` and `head_sha`.
- Tighten to `RECEIPT_INVALID` (`exit_code: 3`) when the receipt JSON is corrupt, disallowed, or mismatched.

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "release-receipt-gate": {
      "hooks": [
        {
          "id": "release-receipt-gate",
          "stage": "release",
          "when": "before",
          "mode": "sync",
          "action": "verify_receipt"
        }
      ]
    }
  }
}
```
