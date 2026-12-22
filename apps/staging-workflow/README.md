# staging-workflow

`staging-workflow` is a `delivery-gate` hooks and guard app that manages staging branch lifecycles, rollup verification, and direct push protection.

## MCP Tools (`mcp_tools`)

- `staging_start` (`rw`): Validate a staging branch name, optionally create the remote branch from `default_branch` via `gh api`, and persist local state with `base_oid`.
- `staging_status` (`ro`): List active registered staging branches or inspect one branch with its `verified_commits` count and optional remote compare summary.
- `staging_sync` (`rw`): Merge `default_branch` into a registered staging branch via `gh api repos/{repo}/merges` and return a structured conflict outcome without force-pushing.
- `staging_promote` (`rw`): Compare `default_branch...<branch>`, block promotion with `UNVERIFIED_COMMITS` if any commit is unverified, and open a rollup pull request targeting `default_branch`.
- `staging_close` (`rw`): Remove the local state record and optionally delete the remote branch.

## Hook Actions (`action.run`)

- `staging_init`: Register a staging branch for a repository (rejects empty or `default_branch` names).
- `staging_check`: Check whether a staging branch is registered and valid.
- `staging_record_merge`: Record verified merge commit SHAs for merges into a registered staging branch, and remove the state record when the staging branch itself merges into `default_branch`.
- `staging_rollup_check`: Verify every commit in a staging rollup pull request. Tightens with `3 / FIX_CONTRACT` on unverified commits or wrong target base, and tightens with `5 / NEEDS_OWNER` on verified rollups when `require_owner_on_rollup` is enabled (default `true`).

## Guard (`guard.eval`)

- Denies `git push` targeting any registered staging branch (explicit refspec, `refs/heads/`, forced refspec, `--all`, `--mirror`, wildcard refspecs, or implicit push while on a staging branch).
- Asks for confirmation on implicit or symbolic `git push` when the current branch is unknown.
- Allows pushes to non-staging branches and `--tags` pushes.

## Example Configuration

```json
{
  "version": 4,
  "apps": {
    "staging-workflow": {
      "hooks": [
        {
          "id": "staging-rollup-check",
          "stage": "gate_evaluate",
          "when": "before",
          "mode": "sync",
          "action": "staging_rollup_check"
        },
        {
          "id": "staging-record-merge",
          "stage": "merge",
          "when": "after",
          "mode": "sync",
          "action": "staging_record_merge"
        }
      ]
    }
  }
}
```
