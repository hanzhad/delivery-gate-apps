# ai-config-guard Rules

`ai-config-guard` protects MCP configuration files, AI hook configurations, IDE auto-approve settings, and AI rules files.

## Rules

- Do not enable `"chat.tools.autoApprove": true` in IDE or agent settings (`TH-115`, `TH-310`).
- Do not write or modify `.mcp.json`, `.cursor/mcp.json`, `.vscode/mcp.json`, or Windsurf MCP configs without owner review (`TH-114`, `TH-310`).
- Do not add command hooks to `.claude/settings*.json` without owner review (`TH-115`, `TH-310`).
- Do not include invisible Bidi controls, zero-width characters, or Unicode tag characters in AI rules files (`TH-117`).
- Keep read-only inspection allowed so you can audit suspicious configuration files safely.