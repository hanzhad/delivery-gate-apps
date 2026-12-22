# agent-devcontainers-orchestrator

Connects `delivery-gate` to isolated devcontainer slots managed by `devcontainer-orchestrator`.

## Why It Helps

Keeps code edits, builds, and tests inside isolated containers instead of your host machine. Protects orchestrator state files and prevents unauthorized slot actions.

## What It Provides

- Isolated container slot creation, resume, status, file access, command execution, parking, and release.
- Safety guards that protect lease state and enforce session boundaries.

## Prerequisites

- `devcontainer-orchestrator` reachable over `local`, `docker`, `wsl`, or `ssh`.

## Common Options

- `transport`: `docker` (default), `local`, `wsl`, or `ssh`.
- `ssh_target`: remote SSH host when `transport` is `ssh`.
- `engine_container`: container name for `docker` or `wsl`.
- `engine_bin`: orchestrator executable name.
- `projects_root`: projects root directory override.

## Install

```sh
delivery-gate app install agent-devcontainers-orchestrator
```
