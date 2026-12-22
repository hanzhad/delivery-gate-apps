# osv-pkg-guard Rules

`osv-pkg-guard` screens package installs against OSV advisories and public registry metadata without API keys.

## Rules

- Do not bypass `deny` verdicts for `MAL-*` malware advisories or critical vulnerabilities.
- Pause and confirm with the owner when `osv-pkg-guard` returns `ask` for install scripts, new packages, low download counts, yanked releases, corrupt lockfiles, or offline checks.
- Run `delivery-gate app run osv-pkg-guard check <ecosystem>:<package>` or `delivery-gate app run osv-pkg-guard scan-lockfile <path>` to verify packages before retrying an install.