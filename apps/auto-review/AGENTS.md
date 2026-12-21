# auto-review Rules

`auto-review` evaluates automated pull request review verdicts from native GitHub pull request reviews and trusted check runs.

## Rules

- Wait for a trusted `APPROVED` review or passing check run matching the current head commit before merging.
- Fix every finding reported by `auto-review` instead of dismissing or bypassing the review.
- Never spoof review check runs from untrusted apps.
