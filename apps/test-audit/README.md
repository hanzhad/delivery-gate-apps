# test-audit

Guidance skill for auditing existing test suites and CI pipelines before behavior-preserving cleanup.

## Why It Helps

Finds slow, fragile, redundant, or vacuous tests and structures safe overhaul waves without losing coverage.

## What It Includes

- `SKILL.md`: audit boundaries and test-tier disposition table.
- `references/db-and-ci-contracts.md`: database isolation and CI contract checks.
- `references/ledger-and-waves.md`: audit ledger format and staged overhaul waves.

## Install

```sh
delivery-gate app install -g test-audit
delivery-gate rules sync
```
