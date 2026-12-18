# diff-budget

`diff-budget` enforces line and byte limits across `zero`, `test`, and `prod` diff buckets.

## Provides

- `reviewer`: `reviewer.health`, `reviewer.evaluate`, `reviewer.format_rollup_bypass_marker`.
- `hooks`: `action.describe`, `action.run` (`check`).

## Prerequisites

- Python 3.10+ (when running from source) or the standalone binary.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `check` | `true` | `false` | Check unified `diff_text` against diff-budget limits. |

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `max_prod_lines` | `integer` | `600` | Maximum added lines in production files. |
| `max_prod_bytes` | `integer` | `49152` | Maximum added UTF-8 bytes in production files. |
| `max_test_lines` | `integer` | `1500` | Maximum added lines in test files. |
| `max_test_bytes` | `integer` | `122880` | Maximum added UTF-8 bytes in test files. |
| `max_zero_bucket_bytes` | `integer` | `2097152` | Maximum added UTF-8 bytes in zero-budget files. |
| `test_globs` | `string[]` | `[]` | Extra glob patterns assigned to the `test` bucket. |
| `generated_globs` | `string[]` | `[]` | Extra glob patterns assigned to the `zero` bucket. |
| `fixture_globs` | `string[]` | `[]` | Extra fixture glob patterns assigned to the `zero` bucket. |
| `skip_on_rollup` | `boolean` | `true` | Skip budget checks on verified rollup pull requests. |

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "diff-budget": {
      "max_prod_lines": 600,
      "max_prod_bytes": 49152
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/diff-budget/diff_budget_app.py --stdio
```

2. Send `initialize`, `reviewer.*`, `action.*`, and `shutdown` NDJSON frames on `stdin`.
