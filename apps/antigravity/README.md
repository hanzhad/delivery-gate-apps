# antigravity

Installs the `delivery-gate` plugin bundle, MCP server settings, and safety guard binary for Antigravity.

## Why It Helps

Brings merge-gate tools, project rules, and safety checks directly into Antigravity sessions with no extra scripting required.

## What It Installs

- Plugin metadata, icons, and base guidance rules.
- Read-only and read-write MCP server definitions pointing to `delivery-gate`.
- Compiled standalone guard binary for tool-call checks.
- Project onboarding and isolated-slot delivery skills.
- Per-project rules and skills synced under `.agents/`.

## Prerequisites

- `delivery-gate` installed in `$DELIVERY_GATE_HOME/bin`.

## Install

```sh
delivery-gate app install -g antigravity
delivery-gate rules sync
```
