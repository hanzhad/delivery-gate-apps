# staging-workflow Rules

`staging-workflow` registers staging branches, tracks verified merge commits, verifies rollup pull requests, and blocks direct pushes to active staging branches.

## Rules

- Register each staging branch with `staging_init` before merging slice pull requests into it.
- Never use `git push` directly to an active staging branch or run `git push --all` or `git push --mirror`.
- Merge slice pull requests into staging only through the merge gate so `staging_record_merge` records every commit.
- Verify rollup pull requests with `staging_rollup_check` before merging a staging branch into the default branch.
