# auto-review

`auto-review` implements `ReviewerPort` by evaluating pull request review and comment markers (`<!-- auto-review: {...} -->` and legacy markers).

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.

## Prerequisites

- An automated review bot or workflow that posts `<!-- auto-review: {...} -->` markers on pull requests.
- Go 1.24+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `trusted_logins` | `string[]` | non-PR-author bots | Author logins trusted to post review markers. |
| `allow_skipped_low_risk` | `boolean` | `false` | Treat `skipped_low_risk` verdicts as `CLEAN` instead of `NEEDS_OWNER`. |

Legacy CLI options such as `ssh_target` and `harness` are accepted and ignored for backward compatibility.

## Marker Fields

- Set `"non_blocking": true` in a trusted `<!-- auto-review: {...} -->` marker to return `FINDINGS` on the head commit without adding its SHA to `finding_commits`.
- Omit `non_blocking` or set `"non_blocking": false` to include the commit SHA in `finding_commits`.

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "auto-review": {
      "allow_skipped_low_risk": false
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
