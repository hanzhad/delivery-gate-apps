# host-tools-guard Rules

`host-tools-guard` is an executable segment-aware guard that confirms mutating or ambiguous `sudo`, `wsl` root, `winget`, and `choco` commands.

## Rules

- Do not bypass confirmation prompts for `sudo`, `wsl` root, `winget`, or `choco` commands.
- Prefer isolated container slots via `ado exec` or `devcontainer-orchestrator exec` over host-level privilege escalation.
- Keep `allow_sudo_prefixes` limited to absolute non-shell executable paths.
- Pause and confirm with the owner before installing or upgrading host packages.
