# ai-config-guard

Protects AI-agent and IDE configuration files from untrusted command execution and hidden Unicode prompt injection.

## What It Protects

- MCP configuration files: `.mcp.json`, `.cursor/mcp.json`, `.vscode/mcp.json`, and Windsurf `mcp_config.json` (`TH-114`, `TH-310`).
- Agent hook files: `.claude/settings.json` and `.claude/settings.local.json` (`TH-115`, `TH-310`).
- Auto-approve flag: blocks `"chat.tools.autoApprove": true` in IDE and agent settings (`TH-115`, `TH-310`).
- AI rules files: scans `AGENTS.md`, `CLAUDE.md`, `.cursorrules`, `.cursor/rules/**`, `.github/copilot-instructions.md`, `.windsurfrules`, and `.clinerules` for invisible Unicode (`TH-117`).

## Options

- `mcp_mode`: `"ask"` (default) or `"deny"`.
- `hooks_mode`: `"ask"` (default) or `"deny"`.
- `unicode_mode`: `"deny"` (default) or `"ask"`.

## Install

```sh
delivery-gate app install -g ai-config-guard
```