# pr-policy Rules

`pr-policy` evaluates pull request merge policies, owner confirmations, and review rejection limits.

## Rules

- Do not add `<!-- gate: merge = manual -->` or `manual_merge_labels` unless the owner requests manual merge.
- Do not modify files matching `protected_path_globs` without explicit owner confirmation (`confirm_owner: true`).
- Do not target a staging branch matching `default_branch` or `protected_branch_globs`.
- Stop and request owner triage when `CIRCUIT_BREAKER` trips above `max_review_rejections`.
