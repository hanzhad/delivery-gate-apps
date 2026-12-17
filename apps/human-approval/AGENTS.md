# human-approval Rules

`human-approval` requires non-bot human pull request approvals matching the current head commit.

## Rules

- Obtain at least `min_approvals` approving reviews from non-author human reviewers on the current head commit.
- Resolve every active `CHANGES_REQUESTED` review before requesting a merge gate evaluation.
- Push a new review after new commits because stale approvals on older commits do not count.
- Never use bot accounts or excluded review markers to satisfy human approval checks.
