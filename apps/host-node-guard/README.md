# host-node-guard

Controls running Node.js, npm, npx, yarn, pnpm, bun, and deno directly on your host machine.

## Why It Helps

Prompts or blocks host JavaScript and TypeScript runtime calls while allowing them inside isolated container slots.

## Common Options

- `mode`: `"ask"` (default) or `"deny"`.
- `binaries`: list of runtime names guarded on the host.
- `exempt_tools`: container execution tools exempt from host checks.

## Install

```sh
delivery-gate app install -g host-node-guard
```
