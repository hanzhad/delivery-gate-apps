# base-security

Provide default global host and supply-chain security guards for `delivery-gate`.

## When to Use

Use this preset as the default global security baseline in `$DELIVERY_GATE_HOME/config.json`.

## Included Apps

Enabled by default:

- `engine-self-protection`: protects `delivery-gate` binaries, configuration, locks, and state from tampering.
- `secrets-guard`: blocks access to secret files and credential leaks in tool calls.
- `host-tools-guard`: guards dangerous host shell tools and destructive commands.
- `untrusted-repo-guard`: guards agent operations inside untrusted repositories.
- `osv-pkg-guard`: blocks package installations with known OSV vulnerabilities.
- `host-node-guard`: prompts before running JavaScript and TypeScript runtimes on the host (`options.mode: "ask"`).

Optional (disabled by default):

- `socket-pkg-guard`: checks package installations against Socket behavioral supply-chain signals (`enabled: false`).

## Default Options

- `engine-self-protection`, `secrets-guard`, `host-tools-guard`, `untrusted-repo-guard`, and `osv-pkg-guard` run with their default app options.
- `host-node-guard` sets `options.mode` to `"ask"`.
- `socket-pkg-guard` sets `enabled` to `false` until you configure an API key.

## Enable `socket-pkg-guard`

1. Add `SOCKET_API_KEY` to `$DELIVERY_GATE_HOME/.env` as a regular `0600` file (not a symlink).
2. Enable `socket-pkg-guard` in `$DELIVERY_GATE_HOME/config.json`:

```json
{
  "version": 4,
  "kind": "global",
  "presets": [
    { "app": "official", "name": "base-security" }
  ],
  "apps": {
    "socket-pkg-guard": {
      "enabled": true
    }
  }
}
```

## Disable Individual Apps

Set `enabled` to `false` for any app under `apps` in `$DELIVERY_GATE_HOME/config.json`:

```json
{
  "version": 4,
  "kind": "global",
  "presets": [
    { "app": "official", "name": "base-security" }
  ],
  "apps": {
    "host-node-guard": {
      "enabled": false
    }
  }
}
```
