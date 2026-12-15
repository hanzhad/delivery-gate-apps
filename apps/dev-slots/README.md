# dev-slots

`dev-slots` (alias `agent-devcontainers`) implements `WorkspacePort` and slot guard rules over the `devcontainer-orchestrator` Operator JSON API.

## Provides

- `workspace`: `workspace.resolve_project_root`, `workspace.acquire`, `workspace.resume`, `workspace.status`, `workspace.verify_session_lease`, `workspace.exec`, `workspace.fs_read`, `workspace.fs_grep`, `workspace.fs_glob`, `workspace.fs_diff`, `workspace.fs_write`, `workspace.fs_edit`, `workspace.park`, `workspace.release`.
- `guard`: `guard.eval` (protects orchestrator state and lease tokens, and enforces session binding on `devcontainer-orchestrator` commands).

## Prerequisites

- `devcontainer-orchestrator` reachable via `local`, `docker`, `wsl`, or `ssh`.
- Python 3.10+ (when running from source) or the standalone binary.

## Options

| Option | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `transport` | `string` | `docker` | Transport (`local`, `docker`, `wsl`, or `ssh`). |
| `ssh_target` | `string` | `""` | Remote SSH host when `transport` is `ssh`. |
| `engine_container` | `string` | `devcontainer-orchestrator` | Container name for `docker` or `wsl` transports. |
| `engine_bin` | `string` | `devcontainer-orchestrator` | Orchestrator binary name. |
| `projects_root` | `string` | `/projects` | Projects root override. |
| `remote_project_root` | `string` | `null` | Fixed POSIX project root for remote transports. |

## Configuration Example

```json
{
  "version": 2,
  "workspace": {
    "kind": "dev-slots",
    "transport": "docker",
    "engine_container": "devcontainer-orchestrator"
  }
}
```

## Run Locally

1. Start the stdio loop from the repository root.

```sh
python3 apps/dev-slots/dev_slots.py --stdio
```

2. Send `initialize`, `workspace.*`, `guard.eval`, and `shutdown` NDJSON frames on `stdin`.
