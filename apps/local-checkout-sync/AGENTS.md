# local-checkout-sync Rules

`local-checkout-sync` fast-forwards a clean local checkout after a pull request merge.

## Rules

- Run `local-checkout-sync` only on the `after` `merge` lifecycle stage.
- Keep the local checkout clean and on the base branch so fast-forward succeeds.
- Inspect the warning reason when `local-checkout-sync` skips a dirty, diverged, or non-default checkout.
