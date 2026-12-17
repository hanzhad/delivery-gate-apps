# linear

`linear` implements `TrackerPort` for Linear issues using the Linear GraphQL API.

## Provides

- `tracker`: `tracker.health`, `tracker.extract_refs`, `tracker.validate_open`, `tracker.ensure_plan_tickets` (capability `plan_sync`).

## Prerequisites

- Set `LINEAR_API_KEY` in `<repo>/.delivery-gate/.env` or the process environment.
- Use Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `teams` | `string[]` | `["*"]` | Allowed Linear team key prefixes. |
| `default_team` | `string` | first team | Team key used when creating new plan issues. |
| `required` | `boolean` | `true` | Require at least one valid open Linear issue reference. |

## Configuration Example

```json
{
  "version": 3,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "apps": {
    "linear": {
      "teams": ["ENG"],
      "default_team": "ENG",
      "required": true
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/linear/linear_app.py --stdio
```

2. Send `initialize`, `tracker.*`, and `shutdown` NDJSON frames on `stdin`.
