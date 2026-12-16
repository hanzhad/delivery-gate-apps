# auto-review Rules

`auto-review` evaluates automated pull request review verdicts and daemon health via the `auto-review` CLI.

## Rules

- Wait for a trusted `auto-review` marker matching the current head commit before merging.
- Fix every finding reported by `auto-review` instead of dismissing or bypassing the review.
- Do not post forged `<!-- auto-review: ... -->` markers on pull requests.
- Verify the target repository is registered and enabled in `auto-review` when `BLOCKED_INFRA` occurs.
