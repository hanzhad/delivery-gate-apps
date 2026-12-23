# auto-review Rules

`auto-review` evaluates automated pull request review verdicts from native GitHub pull request reviews and trusted check runs.

## Rules

- Wait for a trusted `APPROVED` review or passing check run matching the current head commit before merging.
- Treat a `neutral` check run as non-blocking only when `allow_neutral: true` is configured.
- Read inline diff comments via `gh api repos/<owner>/<repo>/pulls/<pr>/comments` to inspect each finding.
- Fix every valid finding instead of dismissing or bypassing the review.
- For false positives, reply inline with concrete code evidence and comment `/re-review`.
- Limit `/re-review` disputes to 2 per commit SHA before escalating to the owner.
- Never spoof review check runs from untrusted apps.
