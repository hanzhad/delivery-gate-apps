# starter

Provides a minimal example app that demonstrates custom gate checks and diff scanning.

## Why It Helps

Gives developers a clean starting point when building their own `delivery-gate` extensions.

## What It Provides

- `echo`: returns event metadata for debugging.
- `check`: scans added diff lines for configured forbidden substrings.

## Common Options

- `forbidden_substrings`: list of strings flagged in added diff lines.
- `require_clean`: fail the check when any forbidden substring appears (default `false`).

## Install

```sh
delivery-gate app install starter
```
