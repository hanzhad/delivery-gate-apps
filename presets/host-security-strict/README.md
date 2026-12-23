# host-security-strict

Provides the Echelon 2 host security pack for strict supply-chain protection.

## Opt-In Setup

Activate this preset globally when you want strict Echelon 2 checks:

1. Run `delivery-gate preset update official/host-security-strict`.
2. Pipe global config JSON into `delivery-gate config set --global --stdin-json`:
   ```json
   {"version": 4, "presets": [{"app": "official", "name": "host-security-strict"}]}
   ```
3. Run `delivery-gate shell-harness install --confirm-owner`.
4. Restart your shell or coding agent session.
5. Verify active apps with `delivery-gate app list`.
6. Check home health with `delivery-gate doctor`.

## Guard Check Requirement

`delivery-gate guard check` requires an installed harness app that provides `exec_tools`.

## Elevated Path Note

`--elevated-path` is an opt-in flag on `delivery-gate shell-harness install` and `delivery-gate shell-harness uninstall`.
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

Switch back to `official/host-security-basic` or remove global shell harness shims completely.

### Roll back to Echelon 1

1. Run `delivery-gate preset update official/host-security-basic`.
2. Pipe global config JSON into `delivery-gate config set --global --stdin-json`:
   ```json
   {"version": 4, "presets": [{"app": "official", "name": "host-security-basic"}]}
   ```
3. Run `delivery-gate preset remove official/host-security-strict` to remove the cached preset.
4. Restart your shell session.

### Remove all global shell hooks

1. Run `delivery-gate shell-harness uninstall`.
2. Deactivate the preset with `delivery-gate config set --global --stdin-json`:
   ```json
   {"version": 4, "presets": []}
   ```
3. Run `delivery-gate preset remove official/host-security-strict` to remove the cached preset.
4. Restart your shell session.
