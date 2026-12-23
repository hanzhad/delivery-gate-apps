# host-security-strict

Provides the Echelon 2 host security pack for strict supply-chain protection.

## Opt-In Setup

Install this preset globally when you want strict Echelon 2 checks:

1. Run `delivery-gate preset install official/host-security-strict --global`.
2. Restart your shell or coding agent session.
3. Verify the active guards with `delivery-gate app list`.

You do not need to edit any JSON file.

## Elevated Path Note

Use `--elevated-path` when a harness command intercepts a package manager or tool on a privileged path.
This flag lets `delivery-gate` evaluate the elevated target path explicitly instead of bypassing the guard.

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
