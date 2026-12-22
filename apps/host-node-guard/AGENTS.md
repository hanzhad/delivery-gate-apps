# host-node-guard Rules

`host-node-guard` guards host execution of JavaScript and TypeScript runtimes while exempting isolated container MCP `exec` tools.

## Rules

- Do not run `node`, `npm`, `npx`, `yarn`, `pnpm`, `bun`, or `deno` directly on the host without owner confirmation, or at all when `mode` is `deny`.
- Execute JavaScript and TypeScript runtimes inside isolated container slots via MCP `exec`.
- Do not bypass host runtime guards using shell wrappers, `.cmd`/`.ps1` shims, or absolute binary paths.
