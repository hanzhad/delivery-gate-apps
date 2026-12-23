# host-security-strict

Provides the Echelon 2 host security pack for strict supply-chain protection.

## Opt-In Setup

Install this preset globally when you want strict Echelon 2 checks:

1. Run `delivery-gate preset install official/host-security-strict --global`.
2. Restart your shell or coding agent session.
3. Verify the active guards with `delivery-gate app list`.

You do not need to edit any JSON file.

## Elevated Path Note

`--elevated-path` is an opt-in flag on `delivery-gate shell-harness install` and `uninstall`.
It writes or restores the Windows `HKLM` system `PATH` to avoid `HKCU` shadowing.
The command fails with `ELEVATION_REQUIRED` when you do not run it as Administrator.

## What It Includes

- `engine-self-protection`: protects delivery-gate configuration, locks, and state files.
- `secrets-guard`: blocks access to private keys, certificates, and local secret files.
- `host-tools-guard`: asks before running privileged or system installer commands.
- `untrusted-repo-guard`: scans untrusted repositories with `scan_profile: "echelon2"`.
- `osv-pkg-guard`: blocks malware, asks for all install scripts, and denies offline installs.
- `ai-config-guard`: guards AI assistant and IDE configuration files from unsafe edits.
- `host-shell-exec-guard`: inspects shell execution and risky one-liners on the host.
- `lockfile-integrity-guard`: checks lockfiles and package index integrity offline.
- `archive-ingress-guard`: inspects archive headers before extraction to block unsafe entries.
- `host-node-guard`: asks before running Node.js or JavaScript tools directly on the host.

## Rollback

Switch back to `official/host-security-basic` or remove global shell hooks completely.

### Roll back to Echelon 1

1. Run `delivery-gate preset remove official/host-security-strict --global`.
2. Run `delivery-gate preset install official/host-security-basic --global`.
3. Restart your shell session.

### Remove all global shell hooks

1. Run `shell-harness uninstall` to remove shell hooks from your profile.
2. Run `delivery-gate preset remove official/host-security-strict --global`.
3. Restart your shell session.
