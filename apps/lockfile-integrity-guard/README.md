# lockfile-integrity-guard

Standalone offline guard app (`provides: ["guard"]`) for supply-chain integrity checks.

## Threat Coverage

- `TH-218`: Detects suspicious resolved URLs, plaintext HTTP tarballs, git/ssh/file overrides, and untrusted hosts in `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, and `bun.lock`.
- `TH-213`: Detects index and registry overrides in `.npmrc` (`registry=`, `@scope:registry=`), `pip.conf`, `pip.ini` (`index-url`, `extra-index-url`), `uv.toml`, and `pyproject.toml`.

## Scope Boundary

This app inspects only index and registry keys in `.npmrc`. It does not inspect `.npmrc` exec keys (`script-shell`, `onload-script`, `browser`, `editor`).

## Options

- `mode`: `"deny"` (default) or `"ask"`.
- `allowed_hosts`: Optional list of additional trusted registry hostnames.