# host-security-basic

Provides the Echelon 1 host security pack for everyday development with zero JSON editing.

## Quickstart

Install the preset globally and let delivery-gate configure every Echelon 1 guard for you:

1. Run `delivery-gate preset install official/host-security-basic --global`.
2. Restart your shell or coding agent session.
3. Verify the active guards with `delivery-gate app list`.

You do not need to edit any JSON file.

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

Remove the global shell hook integration with `shell-harness uninstall`.

1. Run `shell-harness uninstall` to remove shell hooks from your profile.
2. Run `delivery-gate preset remove official/host-security-basic --global` to deactivate the preset.
3. Restart your shell session.
