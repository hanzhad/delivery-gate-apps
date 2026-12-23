# Host Hygiene Guide

CLI and agent guards inspect only agent `exec` tool calls.
They do not intercept GUI actions, browser downloads, browser extensions, or localhost network traffic.
Follow these host hygiene practices for out-of-scope vectors.

## Win+R ClickFix (`TH-303`, `TH-312`)

- Never paste commands from CAPTCHA checks, fake browser updates, or meeting prompts into Windows `Win+R`, `cmd`, or PowerShell.
- Close any page that asks you to press `Win+R`, `Ctrl+V`, and `Enter`.
- Treat `mshta`, `bitsadmin`, `irm`, and `powershell -enc` clipboard prompts as malware.

## Fake Installers (`TH-305`)

- Do not install `.msi`, `.exe`, `.dmg`, or `.pkg` files sent during interviews or chat threads.
- Download developer tools and SDKs only from official vendor domains.
- Verify the publisher signature and checksum before running any installer.

## Browser Localhost Crypto Wallets (`TH-306`)

- Use a separate browser profile for local development and untrusted web apps.
- Do not install wallet extensions (for example, MetaMask or Phantom) in your development browser profile.
- Run untrusted frontends inside an isolated container or virtual machine.

## 0.0.0.0 Day and CSWSH (`TH-313`)

- Bind local dev servers to `127.0.0.1` instead of `0.0.0.0`.
- Validate the `Origin` header on local WebSocket servers before accepting connections.
- Keep browsers updated to receive Private Network Access and localhost security fixes.
