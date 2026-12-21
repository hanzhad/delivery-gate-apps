# auto-review

`auto-review` implements `ReviewerPort` by evaluating native GitHub pull request reviews and trusted GitHub App check runs.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.

## Prerequisites

- An automated review bot that submits native GitHub pull request reviews or trusted GitHub App check runs.
- Go 1.24+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `mode` | `"any" \| "review" \| "check_run" \| "both"` | `"any"` | Evaluation mode across native reviews and check runs. |
| `trusted_logins` | `string[]` | non-PR-author bots | Author logins trusted for pull request reviews. |
| `check_run_name` | `string` | unset | Check run name evaluated for automated review verdicts. |
| `trusted_app_slugs` | `string[]` | unset | GitHub App slugs trusted to publish the configured check run. |
| `allow_neutral` | `boolean` | `false` | Treat `neutral` check run conclusions as `CLEAN` instead of `NEEDS_OWNER`. |
| `commit_equivalence` | `"tree" \| "none"` | `"tree"` | Carry over a prior `APPROVED` review when tree and merge-base SHAs match. |

## Configuration Example

```json
{
  "version": 4,
  "apps": {
    "auto-review": {
      "mode": "any",
      "check_run_name": "auto-review",
      "trusted_app_slugs": ["auto-review-app"]
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
go run ./apps/auto-review --stdio
```

2. Send `initialize`, `reviewer.*`, and `shutdown` NDJSON frames on `stdin`.
