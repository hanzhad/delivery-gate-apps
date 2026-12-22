# local-checkout-sync

Fast-forwards a clean local repository checkout to the base branch after a pull request merges.

## Why It Helps

Keeps your local default branch up to date automatically without risking uncommitted work.

## Behavior

- Skips synchronization in read-only mode.
- Logs a warning and leaves your checkout untouched if it is dirty, diverged, or on another branch.

## Common Options

- `remote`: Git remote name to fetch from (default `"origin"`).

## Install

```sh
delivery-gate app install local-checkout-sync
```
