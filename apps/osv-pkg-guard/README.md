# osv-pkg-guard

Zero-token package supply-chain guard that screens installs against OSV and public npm and PyPI metadata.

## Behavior

- Denies `MAL-*` malware advisories immediately from OSV `/v1/querybatch`.
- Enforces `block_critical_cves` and `critical_cve_action` for critical vulnerabilities.
- Prompts on npm `preinstall`, `install`, and `postinstall` scripts, young packages, low weekly downloads, and yanked PyPI releases.
- Screens host whole-project installs using lockfiles (`package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`, `uv.lock`, `poetry.lock`, `requirements.txt`, `Cargo.lock`, `composer.lock`, `go.sum`) or manifests (`package.json`, `pyproject.toml`, `Cargo.toml`, `composer.json`, `go.mod`).
- Fails closed on corrupt lockfiles and preserves container `on_container_lockfile` handling without reading host `cwd`.
- Caches clean verdicts under `$PR_GATE_STATE_DIR/cache/osv-pkg-guard/` and fails closed on offline or timeout errors.

## CLI Actions

```bash
delivery-gate app run osv-pkg-guard check npm:lodash@4.17.21
delivery-gate app run osv-pkg-guard scan-lockfile package-lock.json
```