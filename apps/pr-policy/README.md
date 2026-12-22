# pr-policy

`pr-policy` enforces merge policies, protected paths, protected staging branches, owner labels, manual directives, and review rejection circuit breakers.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker` (`run_last: true`, `priority: 950`, `evaluates_on_findings: true`).
- `hooks`: `action.describe`, `action.run` (`validate_staging_branch`, `check_clean_worktree`).

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `validate_staging_branch` | `true` | `false` | Validate staging branch names against `default_branch` and `protected_branch_globs`. |
| `check_clean_worktree` | `true` | `false` | Verify the working tree is clean with `git status --porcelain`. |

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `merge_policy` | `string` | `"auto"` | Merge policy (`"auto"`, `"staging_only"`, or `"manual"`). |
| `manual_merge_labels` | `string[]` | `[]` | Pull request labels that force `READY_NO_MERGE`. |
| `honor_body_manual_directive` | `boolean` | `true` | Honor `<!-- gate: merge = manual -->` in pull request bodies. |
| `require_owner_labels` | `string[]` | `[]` | Labels that require owner confirmation with `receipt_eligible: false`. |
| `protected_path_globs` | `string[]` | `[]` | File globs that require owner confirmation before merge. |
| `protected_branch_globs` | `string[]` | `[]` | Branch globs disallowed for staging branches. |
| `max_review_rejections` | `integer \| null` | `3` | Maximum unique finding commits before `CIRCUIT_BREAKER` trips. |
| `require_verified_commits` | `boolean` | `false` | Require owner confirmation when any pull request commit lacks verified signature metadata. |
| `require_clean` | `boolean` | `true` | Require a clean git working tree when running `check_clean_worktree`. |

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "pr-policy": {
      "merge_policy": "auto",
      "max_review_rejections": 3
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/pr-policy/pr_policy_app.py --stdio
```

2. Send `initialize`, `reviewer.*`, `action.*`, and `shutdown` NDJSON frames on `stdin`.
