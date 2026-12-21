# local-checkout-sync

`local-checkout-sync` fast-forwards a clean local checkout to the remote base branch after a pull request merge.

## Provides

- `hooks`: `action.describe` and `action.run` (`sync`).

## Prerequisites

- `git` available on `PATH`.

## Actions

| Action | Read-Only | Mutating | Description |
| :--- | :--- | :--- | :--- |
| `sync` | `false` | `true` | Fast-forward a clean local checkout after merge. |

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `remote` | `string` | `"origin"` | Git remote name to fetch from. |

## Behavior

- Skip synchronization and return `continue` when `read_only` is true.
- Return `continue` with a warning when the checkout is dirty, diverged, or on a different branch.
- Never fail or tighten the merge verdict when local synchronization cannot proceed.

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "local-checkout-sync": {
      "hooks": [
        {
          "id": "local-checkout-sync",
          "stage": "merge",
          "when": "after",
          "mode": "sync",
          "action": "sync"
        }
      ]
    }
  }
}
```
