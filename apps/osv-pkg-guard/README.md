# osv-pkg-guard

Screens package installs against OSV malware advisories and public npm and PyPI metadata without API keys.

## Why It Helps

Blocks known malicious packages and critical vulnerabilities before they install, and warns on risky install scripts, very new packages, or yanked releases.

## What It Checks

- Denies `MAL-*` malware advisories immediately from OSV.
- Screens critical vulnerabilities, install scripts, package age, download counts, and yanked releases.
- Checks lockfiles and manifests across npm, PyPI, Cargo, Composer, and Go.
- Caches clean verdicts locally and fails closed on offline errors or corrupt lockfiles.

## CLI Usage

```sh
delivery-gate app run osv-pkg-guard check npm:lodash@4.17.21
delivery-gate app run osv-pkg-guard scan-lockfile package-lock.json
```
