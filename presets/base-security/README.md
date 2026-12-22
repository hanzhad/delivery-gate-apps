# base-security

Provides the default global security baseline for your machine and package installs.

## Why It Helps

Protects secrets, delivery-gate configuration, untrusted clones, and package installations across all repositories without extra setup.

## What It Installs

Enabled by default:

- `engine-self-protection`: protects delivery-gate configuration, locks, and state files.
- `secrets-guard`: blocks access to private keys, certificates, and local secret files.
- `host-tools-guard`: asks before running `sudo`, `winget`, or `choco`.
- `untrusted-repo-guard`: screens clones from untrusted owners and enforces quarantine rules.
- `osv-pkg-guard`: blocks known malware and critical vulnerabilities using OSV data.
- `host-node-guard`: asks before running Node.js or JavaScript tools directly on the host.

Optional (disabled by default):

- `socket-pkg-guard`: adds Socket.dev behavioral package checks once you configure `SOCKET_API_KEY`.

## Enable Optional Checks

Store `SOCKET_API_KEY` in your global delivery-gate credentials file (mode `0600`), then enable `socket-pkg-guard` in `$DELIVERY_GATE_HOME/config.json`.
