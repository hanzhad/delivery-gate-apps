# release-receipt-gate

Verifies a valid merge or gate receipt before releasing a workspace slot.

## Why It Helps

Prevents releasing a workspace before its changes have passed the required gate check or merged cleanly.

## Behavior

- Runs before workspace release.
- Blocks release with `RECEIPT_MISSING` when no matching receipt exists.
- Blocks release with `RECEIPT_INVALID` when a receipt is corrupt, expired, or mismatched.

## Install

```sh
delivery-gate app install release-receipt-gate
```
