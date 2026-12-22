# auto-review

Checks automated pull request review approvals from native GitHub reviews and trusted GitHub App check runs.

## Why It Helps

Lets teams gate merges on automated code review without waiting for manual human approval on every pull request.

## What It Checks

- Native pull request reviews from trusted bot accounts.
- Check runs published by configured GitHub Apps.
- Optional tree-equivalence carryover when commits match an earlier approved tree.

## Common Options

- `mode`: `"any"` (default), `"review"`, `"check_run"`, or `"both"`.
- `trusted_logins`: bot logins allowed to approve pull requests.
- `check_run_name`: check run name containing the automated review verdict.
- `trusted_app_slugs`: GitHub App slugs trusted to publish that check run.
- `allow_neutral`: treat `neutral` check conclusions as passing (default `false`).
- `commit_equivalence`: `"tree"` (default) or `"none"`.

## Install

```sh
delivery-gate app install auto-review
```
