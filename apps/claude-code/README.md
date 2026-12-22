# claude-code

Installs `delivery-gate` hooks, MCP servers, and per-project rules for Claude Code.

## Why It Helps

Connects Claude Code directly to your merge-gate policies and keeps project rules synchronized inside `.claude/`.

## What It Installs

- Plugin manifest and MCP server definitions (`delivery-gate-ro`, `delivery-gate-rw`).
- Merged `PreToolUse` and `Stop` hooks in `settings.json`.
- Per-project rules and skills synced under `.claude/`.

## Prerequisites

- `delivery-gate` installed in `$DELIVERY_GATE_HOME/bin`.

## Install

```sh
delivery-gate app install -g claude-code
delivery-gate rules sync
```
