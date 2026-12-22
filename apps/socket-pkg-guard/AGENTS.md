# socket-pkg-guard Rules

`socket-pkg-guard` evaluates package installations against Socket.dev behavioral and malware PURL analysis.

## Rules

- Configure `SOCKET_API_KEY` in `$DELIVERY_GATE_HOME/.env` when `socket-pkg-guard` is enabled.
- Never log, print, or store `SOCKET_API_KEY` values in command output or cache files.
- Run `delivery-gate app run socket-pkg-guard scan-lockfile [path]` to scan large lockfiles and warm the verified cache.
- Do not bypass malware `deny` verdicts or weaken alert options in project configurations.
