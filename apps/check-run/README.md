# check-run

Verifies that pull request CI checks, lint checks, and required status checks pass before merge.

## Why It Helps

Blocks broken or unchecked changes from merging into your default branch.

## Common Options

- `require_ci`: require at least one passing check run and no failing or pending checks.
- `require_lint`: require a passing lint check run or job step.
- `lint_check`: explicit check or step name to treat as lint.
- `allow_commit_status`: include legacy commit statuses alongside check runs.
- `names` / `name`: required check-run or step names.
- `exclude_names`: check-run names to ignore (case-insensitive).

## Install

```sh
delivery-gate app install check-run
```
