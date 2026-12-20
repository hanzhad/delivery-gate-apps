---
name: pin-vault
description: >-
  Store, inspect, or unlock local secrets with `pin-vault` and deliver tokens
  to receiver commands on `stdin`. Use when a workflow needs a PIN-protected
  local credential or non-secret vault metadata.
---

# pin-vault

`pin-vault` is a local CLI that stores encrypted secrets behind an owner PIN.
On unlock, `pin-vault` decrypts one entry and pipes the secret to a registered receiver command on `stdin`.

## Security Boundaries

- **WARNING:** Never ask the owner for a PIN, passphrase, or secret value in chat.
- **WARNING:** Never paste, log, or echo decrypted secrets into chat, files, or command arguments.
- `pin-vault` exposes zero MCP servers, zero network listeners, and zero background daemons.
- Keep all unlock and secret-entry steps in the owner's local terminal.

## Agent Workflow

1. Run `pin-vault list` or `pin-vault list --json` to inspect stored entry names and non-secret metadata without a PIN.
2. Run `pin-vault --help` before giving the owner any `pin-vault` command.
3. Verify exact subcommand syntax from the local `--help` output rather than guessing flags.
4. Give the owner the verified terminal command to run interactively.
