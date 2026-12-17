# claude-code

`claude-code` installs `delivery-gate` plugin hooks and MCP servers into `~/.claude/` and projects per-project rules.

## Provides

- `harness`: `harness.install`, `harness.check`, `harness.uninstall`, `harness.sync_rules`.

## Prerequisites

- `delivery-gate` binary installed under `$DELIVERY_GATE_HOME/bin`.
- Python 3.10+ (when running from source) or the standalone binary.

## Installed Files and Rule Projection

- `plugins/delivery-gate/.claude-plugin/plugin.json`
- `plugins/delivery-gate/.mcp.json` (`delivery-gate-ro`, `delivery-gate-rw`)
- `plugins/delivery-gate/hooks/hooks.json` and merged `PreToolUse` / `Stop` hooks in `settings.json`
- `harness.sync_rules` writes `<project>/.claude/rules/dg-<app>.md` and `<project>/.claude/skills/dg-<app>/SKILL.md` with `<!-- delivery-gate:managed app=<app> -->`, refusing symlinks and unmanaged files.

## Run Locally

1. Start the stdio harness loop from the repository root.

```sh
python3 apps/claude-code/claude_code_app.py --stdio
```

2. Send `initialize`, `harness.install`, `harness.check`, `harness.uninstall`, or `harness.sync_rules` NDJSON frames on `stdin`.
