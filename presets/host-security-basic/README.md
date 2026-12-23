# host-security-basic

Provides the Echelon 1 host security pack for everyday development.

## Quickstart

Activate this preset globally and install the shell harness shims:

1. Run `delivery-gate preset update official/host-security-basic`.
2. Pipe global config JSON into `delivery-gate config set --global --stdin-json`:
   ```json
   {"version": 4, "presets": [{"app": "official", "name": "host-security-basic"}]}
   ```
3. Run `delivery-gate shell-harness install --confirm-owner`.
4. Restart your shell or coding agent session.
5. Verify active apps with `delivery-gate app list`.
6. Check home health with `delivery-gate doctor`.

## Guard Check Requirement

`delivery-gate guard check` requires an installed harness app that provides `exec_tools`.

## What It Includes

- `engine-self-protection`: protects delivery-gate configuration, locks, and state files.
- `secrets-guard`: blocks access to private keys, certificates, and local secret files.
- `host-tools-guard`: asks before running privileged or system installer commands.
- `untrusted-repo-guard`: scans untrusted repositories with `scan_profile: "echelon1"`.
- `osv-pkg-guard`: blocks malware and uses `install_script_mode: "smart"` for install scripts.
- `ai-config-guard`: guards AI assistant and IDE configuration files from unsafe edits.
- `host-shell-exec-guard`: inspects shell execution and risky one-liners on the host.
- `host-node-guard`: asks before running Node.js or JavaScript tools directly on the host.

## Rollback

Remove the global shell harness shims and deactivate the preset:

1. Run `delivery-gate shell-harness uninstall`.
2. Deactivate the preset with `delivery-gate config set --global --stdin-json`:
   ```json
   {"version": 4, "presets": []}
   ```
3. Run `delivery-gate preset remove official/host-security-basic` to remove the cached preset.
4. Restart your shell session.
