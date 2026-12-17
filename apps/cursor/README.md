# cursor

`cursor` installs `delivery-gate` hooks and MCP server entries into `~/.cursor/` and projects per-project `.mdc` rules.

## Provides

- `harness`: `harness.install`, `harness.check`, `harness.uninstall`, `harness.sync_rules`.

## Prerequisites

- `delivery-gate` binary installed under `$DELIVERY_GATE_HOME/bin`.
- Python 3.10+ (when running from source) or the standalone binary.

## Installed Files and Rule Projection

- `mcp.json` (`delivery-gate-ro`, `delivery-gate-rw` merged into `mcpServers`)
- `hooks.json` (`preToolUse` and `stop` hooks merged into `hooks`)
- `harness.sync_rules` writes `<project>/.cursor/rules/dg-<app>.mdc` (`alwaysApply: true`) and `<project>/.cursor/skills/dg-<app>/SKILL.md` with `<!-- delivery-gate:managed app=<app> -->`, refusing symlinks and unmanaged files.

## Run Locally

1. Start the stdio harness loop from the repository root.

```sh
python3 apps/cursor/cursor_app.py --stdio
```

2. Send `initialize`, `harness.install`, `harness.check`, `harness.uninstall`, or `harness.sync_rules` NDJSON frames on `stdin`.
