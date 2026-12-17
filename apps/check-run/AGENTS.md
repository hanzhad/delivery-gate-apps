# check-run Rules

`check-run` verifies pull request CI, lint, and named check runs before merge.

## Rules

- Fix every failing check run or job step before requesting a merge gate evaluation.
- Wait for pending checks to complete instead of weakening `require_ci` or `require_lint`.
- Configure `path_rules` to disable CI or lint instances on documentation-only pull requests when appropriate.
