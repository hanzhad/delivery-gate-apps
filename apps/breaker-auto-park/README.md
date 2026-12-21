# breaker-auto-park

`breaker-auto-park` parks the active workspace through `host.workspace_park` when `gate_evaluate` returns `CIRCUIT_BREAKER`.

## Provides

- `hooks`: `action.describe` and `action.run` (`park_on_breaker`).

## Prerequisites

- A `delivery-gate` host supporting `host.workspace_park`.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `park_on_breaker` | `false` | `true` | Park the active workspace when gate evaluation returns `CIRCUIT_BREAKER`. |

## Behavior

- Skip parking and return `continue` when `read_only` is true, `workspace_id` is empty, or the verdict status is not `CIRCUIT_BREAKER`.
- Call `host.workspace_park` with `workspace_id`, `reason`, and optional `holder`.
- Return `continue` with a warning if `host.workspace_park` fails so the `CIRCUIT_BREAKER` verdict remains unchanged.

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "breaker-auto-park": {
      "hooks": [
        {
          "id": "breaker-auto-park",
          "stage": "gate_evaluate",
          "when": "after",
          "mode": "sync",
          "action": "park_on_breaker"
        }
      ]
    }
  }
}
```
