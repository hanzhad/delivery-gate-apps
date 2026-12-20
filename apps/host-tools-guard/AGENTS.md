# host-tools-guard Rules

`host-tools-guard` is a declarative guard that requires owner confirmation before running `sudo`, `winget`, or `choco`.

## Rules

- Do not bypass confirmation prompts for `sudo`, `winget`, or `choco` commands.
- Prefer isolated container slots or user-scoped tooling over host-level package managers and privilege escalation.
- Pause and confirm with the owner before installing or upgrading host packages.
