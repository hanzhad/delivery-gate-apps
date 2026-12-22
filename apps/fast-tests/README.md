# fast-tests

Guidance skill for writing fast, reliable, defect-catching tests across TypeScript, PHP, Go, and Rust.

## Why It Helps

Replaces slow end-to-end checks with millisecond unit tests, boundary matrices, in-process snapshots, and verified fakes.

## What It Includes

- `SKILL.md`: five-tier testing table, stack matrix, and defect-falsification rules.
- `references/fakes-and-e2e-cap.md`: verified fake patterns and end-to-end limits.
- `references/fault-falsification.md`: rules to prevent weak or vacuous assertions.
- `references/stack-snapshots.md`: in-process snapshot examples across four stacks.

## Install

```sh
delivery-gate app install -g fast-tests
delivery-gate rules sync
```
