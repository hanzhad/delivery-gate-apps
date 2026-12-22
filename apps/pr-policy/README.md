# pr-policy

Enforces merge policies, protected paths, staging branch rules, manual merge labels, and review rejection limits.

## Why It Helps

Prevents risky merges, protects sensitive files, and stops repeated failing review loops automatically.

## Common Options

- `merge_policy`: `"auto"` (default), `"staging_only"`, or `"manual"`.
- `manual_merge_labels`: labels that pause automatic merging.
- `honor_body_manual_directive`: honor `<!-- gate: merge = manual -->` in pull request bodies (default `true`).
- `require_owner_labels`: labels that require explicit owner confirmation.
- `protected_path_globs`: file patterns that require owner confirmation before merge.
- `protected_branch_globs`: branch patterns disallowed as staging branches.
- `max_review_rejections`: maximum failed review commits before tripping the circuit breaker (default `3`).
- `require_verified_commits`: require owner confirmation for unsigned commits (default `false`).
- `require_clean`: require a clean working tree in worktree checks (default `true`).

## Install

```sh
delivery-gate app install pr-policy
```
