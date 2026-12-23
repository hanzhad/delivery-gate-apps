# destructive-cmd-guard Rules

`destructive-cmd-guard` denies catastrophic destructive shell commands globally or per project.

## Rules

- Do not run recursive forced deletes targeting `/`, `/*`, or `~`.
- Do not format, wipe, or write directly to `/dev/*` block devices.
- Do not execute shell fork bombs.
- Do not bypass this guard using `sudo`, `doas`, `wsl`, `ssh`, nested shells, or `ado`/`devcontainer-orchestrator` `exec` wrappers.
