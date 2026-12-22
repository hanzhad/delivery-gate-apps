# cursor

Installs `delivery-gate` hooks, MCP servers, and per-project `.mdc` rules for Cursor.

## Why It Helps

Connects Cursor directly to your merge-gate policies and keeps project rules synchronized inside `.cursor/`.

## What It Installs

- MCP server entries (`delivery-gate-ro`, `delivery-gate-rw`) merged into `mcp.json`.
- `preToolUse` and `stop` hooks merged into `hooks.json`.
- Per-project `.mdc` rules and skills synced under `.cursor/`.

## Prerequisites

- `delivery-gate` installed in `$DELIVERY_GATE_HOME/bin`.

## Install

```sh
delivery-gate app install -g cursor
delivery-gate rules sync
```
