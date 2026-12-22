# pr-policy Rules

`pr-policy` evaluates pull request merge policies, owner confirmations, and review rejection limits.

## Merge Policy

- When `merge_policy` is `auto` and `pr_gate_status` returns `OK`, call `gate_merge` immediately without asking for confirmation.
- When `merge_policy` is `manual`, or the gate returns `READY_NO_MERGE` or `NEEDS_OWNER`, pause and ask the owner for explicit confirmation before merging.

## Rules

- Do not add `<!-- gate: merge = manual -->` or `manual_merge_labels` unless the owner requests manual merge.
- Do not modify files matching `protected_path_globs` without explicit owner confirmation (`confirm_owner: true`).
- Do not target a staging branch matching `default_branch` or `protected_branch_globs`.
- Keep the working tree clean before running `check_clean_worktree` (controlled by `require_clean`, default `true`).
- Stop and request owner triage when `CIRCUIT_BREAKER` trips above `max_review_rejections`.
