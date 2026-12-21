# staging-workflow

`staging-workflow` is a `delivery-gate` hooks and guard app that manages staging branch lifecycles, rollup verification, and direct push protection.

## Actions (`action.run`)

- `staging_init`: Register a staging branch for a repository (rejects empty or default branch names).
- `staging_check`: Check whether a staging branch is registered and valid.
- `staging_record_merge`: Record verified merge commit SHAs when a pull request merges into a registered staging branch.
- `staging_rollup_check`: Verify that every commit in a staging rollup pull request is a recorded merge commit or a merge from `base_sha`.

## Guard (`guard.eval`)

- Denies `git push` targeting any registered staging branch (explicit refspec, `refs/heads/`, forced refspec, `--all`, `--mirror`, or implicit push while on a staging branch).
- Asks for confirmation on implicit `git push` when the current branch is unknown.
- Allows pushes to non-staging branches and `--tags` pushes.

## Example Configuration

```json
{
  "version": 3,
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
