# socket-pkg-guard

Executable `api_version: 1` supply-chain guard app for `delivery-gate`.

## Capabilities

- `guard`: `guard.eval` for single-package and whole-project installs across npm, PyPI, Cargo, Composer, and Go.
- CLI actions via `action.run`: `check`, `scan-lockfile`, and `status`.

## Configuration

Set `SOCKET_API_KEY` in `$DELIVERY_GATE_HOME/.env` (or `<repo>/.delivery-gate/.env` for project scope).

```json
{
  "version": 4,
  "apps": {
    "socket-pkg-guard": {
      "enabled": true,
      "on_missing_key": "ask",
      "on_infra_error": "ask",
      "on_container_lockfile": "ask",
      "inline_timeout_ms": 1800
    }
  }
}
```

## Actions

- `delivery-gate app run socket-pkg-guard check <purl...>`
- `delivery-gate app run socket-pkg-guard scan-lockfile [path]`
- `delivery-gate app run socket-pkg-guard status`

Default options fail closed on missing keys, API errors, and unparseable lockfiles.
