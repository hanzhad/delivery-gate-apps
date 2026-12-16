# local-worktree

`local-worktree` implements `WorkspacePort` and checkout guard rules using `git worktree` and pure Python stdlib.

## Provides

- `workspace`: `workspace.resolve_project_root`, `workspace.writable_roots`, `workspace.acquire`, `workspace.resume`, `workspace.status`, `workspace.verify_session_lease`, `workspace.exec`, `workspace.fs_read`, `workspace.fs_grep`, `workspace.fs_glob`, `workspace.fs_diff`, `workspace.fs_write`, `workspace.fs_edit`, `workspace.park`, `workspace.release`.
- `guard`: `guard.eval` (protects `local-leases` state files and blocks direct writes to the host checkout).

## Prerequisites

- `git >= 2.25` on `PATH`.
- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `worktrees_dir` | `string` | `$PR_GATE_STATE_DIR/worktrees` | Directory that stores isolated worktrees. |

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "workspace": {
      "app": "local-worktree"
    }
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/local-worktree/local_worktree.py --stdio
```

2. Send `initialize`, `workspace.*`, `guard.eval`, and `shutdown` NDJSON frames on `stdin`.
