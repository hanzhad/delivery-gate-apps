# task-spec

`task-spec` validates problem, boundaries, and acceptance criteria sections in tickets, subagent prompts, and pull requests.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.
- `guard`: `guard.eval`.

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `required_sections` | `string[]` | `["problem", "boundaries", "acceptance_criteria"]` | Required section identifiers or heading names. |
| `inherit_from_epic` | `boolean` | `true` | Inherit missing `problem` and `boundaries` sections from the parent epic body. |
| `enforce_boardless_subagents` | `boolean` | `true` | Validate subagent prompts and add-task briefs when no tracker is active. |
| `require_pr_spec_when_boardless` | `boolean` | `true` | Validate the pull request body when no tracker is active. |

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "task-spec": {
      "required_sections": [
        "problem",
        "boundaries",
        "acceptance_criteria"
      ],
      "inherit_from_epic": true,
      "enforce_boardless_subagents": true,
      "require_pr_spec_when_boardless": true
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/task-spec/task_spec_app.py --stdio
```

2. Send `initialize`, `reviewer.*`, `guard.eval`, and `shutdown` NDJSON frames on `stdin`.
