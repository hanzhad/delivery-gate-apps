# test-writer

`test-writer` enforces `[test-writer] ` commit separation, executable test assertions, and post-test-writer integrity.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.
- `hooks`: `action.describe` and `action.run` (`run`, `verify`).

## Prerequisites

- A `delivery-gate` host with reverse-RPC callbacks (`host.forge_compare`, `host.workspace_commit_log`, `host.workspace_compare`, `host.run_subagent`).
- Python 3.10+ (when running from source) or the standalone binary.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `run` | `false` | `true` | Invoke the `Test Writer` subagent when missing and validate `[test-writer] ` commits. |
| `verify` | `true` | `false` | Validate an existing `[test-writer] ` commit without invoking a subagent. |

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `skip_test_writer` | `boolean` | `false` | Skip `Test Writer` invocation and commit checks. |
| `require_commit` | `boolean` | `false` | Tighten to `FIX_CONTRACT` when `verify` finds no `[test-writer] ` commit. |
| `docs_only` | `boolean` | `false` | Bypass `[test-writer] ` checks for documentation changes. |

## Configuration Example

```json
{
  "version": 2,
  "gates": {
    "reviewers": [
      {
        "kind": "test-writer"
      }
    ]
  },
  "hooks": [
    {
      "id": "test-writer-run",
      "stage": "implement",
      "when": "before",
      "mode": "sync",
      "app": "test-writer",
      "action": "run"
    },
    {
      "id": "test-writer-verify",
      "stage": "implement",
      "when": "after",
      "mode": "sync",
      "app": "test-writer",
      "action": "verify"
    }
  ]
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/test-writer/test_writer.py --stdio
```

2. Send `initialize`, `reviewer.*`, `action.*`, and `shutdown` NDJSON frames on `stdin`.
