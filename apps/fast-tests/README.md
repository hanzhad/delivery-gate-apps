# fast-tests

Pure static skill that guides authoring of defect-falsifying, zero-boot tests, boundary matrices, in-process snapshots, and contract-verified fakes across TypeScript, PHP, Go, and Rust.

## Contents

- `SKILL.md`: Five-tier verification table, stack matrix, and seven defect-falsification laws.
- `references/fakes-and-e2e-cap.md`: Verified fake patterns and closed browser/infra canary rules.
- `references/fault-falsification.md`: Anti-vacuity laws and stack examples.
- `references/stack-snapshots.md`: In-process semantic snapshot patterns across four stacks.

## Installation

```sh
delivery-gate app install -g fast-tests
delivery-gate rules sync
```
