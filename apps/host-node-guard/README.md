# host-node-guard

Executable global and project guard that controls host execution of JavaScript and TypeScript runtimes.

## Behavior

- Guards `node`, `npm`, `npx`, `yarn`, `pnpm`, `bun`, and `deno` on host shell tools (`Bash`, `run_command`, `Shell`).
- Inspects every unwrapped shell segment, including chained commands, `env` wrappers, Windows `.exe`/`.cmd`/`.bat`/`.ps1` shims, and quoted absolute paths.
- Returns `ask` by default, or `deny` when configured with `mode: "deny"`.
- Exempts container MCP execution tools (`exec`, `slot_exec`, any `mcp_*` tool, and wrapped `call_mcp_tool` calls to exempt tools) and ignores non-exec tools.

## Options

| Option | Type | Default | Description |
|---|---|---|---|
| `mode` | `"ask" \| "deny"` | `"ask"` | Decision returned when a guarded runtime runs on the host. |
| `binaries` | `string[]` | `["node", "npm", "npx", "yarn", "pnpm", "bun", "deno"]` | Runtime binary names guarded on host shell tools. |
| `exempt_tools` | `string[]` | `["exec", "slot_exec"]` | Additional tool names exempt from host runtime blocking. |

## Configuration

Enable `host-node-guard` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "apps": {
    "host-node-guard": {
      "mode": "ask"
    }
  }
}
```
