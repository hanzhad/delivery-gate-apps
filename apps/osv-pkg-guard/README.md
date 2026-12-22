# osv-pkg-guard

Zero-token package supply-chain guard that screens installs against OSV and public npm and PyPI metadata.

## Behavior

- Denies `MAL-*` malware advisories immediately from OSV `/v1/querybatch`.
- Enforces `block_critical_cves` and `critical_cve_action` for critical vulnerabilities.
- Prompts on npm `preinstall`, `install`, and `postinstall` scripts, young packages, low weekly downloads, and yanked PyPI releases.
- Caches clean verdicts under `$PR_GATE_STATE_DIR/cache/osv-pkg-guard/` and fails closed on offline or timeout errors.
- Detects container `exec` whole-project installs without falling back to host `cwd`.

## CLI Action

```bash
delivery-gate app run osv-pkg-guard check npm:lodash@4.17.21
```
