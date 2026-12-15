# linear

`linear` implements `TrackerPort` for Linear issues using the Linear GraphQL API.

## Provides

- `tracker`: `tracker.extract_refs`, `tracker.validate_open`, `tracker.ensure_plan_tickets`.

## Prerequisites

- `LINEAR_API_KEY` set in the environment.
- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `teams` | `string[]` | `["*"]` | Allowed Linear team key prefixes. |
| `default_team` | `string` | first team | Team key used when creating new plan issues. |

## Configuration Example

```json
{
  "version": 2,
  "trackers": [
    {
      "kind": "linear",
      "teams": ["ENG"],
      "default_team": "ENG"
    }
  ]
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/linear/linear_app.py --stdio
```

2. Send `initialize`, `tracker.*`, and `shutdown` NDJSON frames on `stdin`.
