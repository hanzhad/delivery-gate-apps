# staging-workflow Rules

`staging-workflow` manages staging branch lifecycles, records verified merges, verifies rollup pull requests, and blocks direct pushes to active staging branches.

## Rules

- Start each staging branch with `staging_start` (or register local state with `staging_init`) before merging slice pull requests into it.
- Never use protected names (`main`, `master`, `staging`, `development`, or `default_branch`) or malformed ref names as staging branches.
- Never use `git push` directly to an active staging branch or run `git push --all` or `git push --mirror`.
- Sync `default_branch` into a staging branch with `staging_sync`; never force-push on merge conflicts.
- Merge slice pull requests into staging only through the merge gate so `staging_record_merge` records every commit.
- Verify and open rollup pull requests with `staging_promote` and `staging_rollup_check` before merging a staging branch into `default_branch`.
- Clean up finished staging branches with `staging_close` or automatic cleanup in `staging_record_merge`.
