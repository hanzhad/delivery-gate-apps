# agent-devcontainers-orchestrator

`agent-devcontainers-orchestrator` implements `WorkspacePort` and slot guard rules over the `devcontainer-orchestrator` JSON and IPC API.

## Provides

- `workspace`: `workspace.resolve_project_root`, `workspace.writable_roots`, `workspace.project_clone`, `workspace.acquire`, `workspace.resume`, `workspace.status`, `workspace.verify_session_lease`, `workspace.exec`, `workspace.fs_read`, `workspace.fs_grep`, `workspace.fs_glob`, `workspace.fs_diff`, `workspace.fs_write`, `workspace.fs_edit`, `workspace.park`, `workspace.release`.
- `guard`: `guard.eval` (protects orchestrator state and lease tokens, enforces session binding, and enforces the coordinator barrier).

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

## Acquire Options

- `config_source`: `"auto"` (default), `"local"`, or `"remote"`.
- `inline_json`: Raw `devcontainer.json` string for sandboxes or overrides.
- `devcontainer_files`: Map of `.devcontainer/` paths to UTF-8 contents (sent via `devcontainer-orchestrator ipc`).

## Configuration Example

```json
{
  "version": 3,
  "apps": {
    "workspace": {
      "app": "agent-devcontainers-orchestrator",
      "transport": "docker",
      "engine_container": "devcontainer-orchestrator"
    }
  }
}
```

## Run Locally

```sh
python3 apps/agent-devcontainers-orchestrator/agent_devcontainers_orchestrator.py --stdio
```
