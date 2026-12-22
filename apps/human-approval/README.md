# human-approval

Requires approving GitHub reviews from real team members on the latest pull request commit.

## Why It Helps

Guarantees human sign-off before changes merge by excluding bot accounts and outdated approvals.

## Common Options

- `min_approvals`: minimum number of approving human reviewers (default `1`).
- `ignore_bots`: ignore bot accounts (default `true`).
- `exclude_logins`: additional usernames excluded from approval counts.
- `exclude_body_markers`: review text markers that disqualify automated reviews.

## Install

```sh
delivery-gate app install human-approval
```
