# downstream-remind

`downstream-remind` emits an advisory reminder when any changed file matches configured glob patterns.

## Provides

- `hooks`: `action.describe` and `action.run` (`remind`).

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `remind` | `true` | `false` | Emit an advisory reminder when changed files match configured globs. |

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `when_any_files_match` | `string[]` | `[]` | Glob patterns that trigger the advisory reminder. |
| `message` | `string` | `""` | Advisory reminder message returned on match. |

## Behavior

- Return `continue` (`"skipped"`) when `when_any_files_match` or `message` is empty.
- Return `continue` (`"no_match"`) when no changed file matches `when_any_files_match`.
- Return `continue` (`"reminder"`) with `reminder` and sorted `matched_files` when any changed file matches.

## Run Locally

1. Start the stdio loop from the repository root.

```sh
go run ./apps/downstream-remind --stdio
```

2. Send `initialize`, `action.describe`, `action.run`, and `shutdown` NDJSON frames on `stdin`.
