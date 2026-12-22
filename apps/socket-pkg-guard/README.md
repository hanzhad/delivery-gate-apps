# socket-pkg-guard

Checks package installations using Socket.dev behavioral analysis and malware detection.

## Why It Helps

Catches suspicious dependency behavior across npm, PyPI, Cargo, Composer, and Go before packages install.

## Prerequisites

- Set `SOCKET_API_KEY` in your global or repository delivery-gate credentials file.

## Common Options

- `on_missing_key`: behavior when `SOCKET_API_KEY` is unset (default `"ask"`).
- `on_infra_error`: behavior on API errors or timeouts (default `"ask"`).
- `on_container_lockfile`: behavior for lockfile installs in containers (default `"ask"`).
- `inline_timeout_ms`: inline check timeout in milliseconds (default `1800`).

## CLI Usage

```sh
delivery-gate app run socket-pkg-guard check <purl...>
delivery-gate app run socket-pkg-guard scan-lockfile [path]
delivery-gate app run socket-pkg-guard status
```
