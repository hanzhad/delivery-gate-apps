# release-receipt-gate Rules

`release-receipt-gate` verifies a merge or gate receipt before releasing a workspace.

## Rules

- Run `release-receipt-gate` on the `before` `release` lifecycle stage.
- Ensure a valid receipt exists in `$PR_GATE_STATE_DIR/receipts/` or `$PR_GATE_STATE_DIR/gate-receipts/` before releasing a workspace.
- Do not bypass `RECEIPT_MISSING` or `RECEIPT_INVALID` verdicts.
