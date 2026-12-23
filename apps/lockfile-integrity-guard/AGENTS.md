# lockfile-integrity-guard Rules

`lockfile-integrity-guard` detects suspicious lockfile resolved URLs (`TH-218`) and package index or registry overrides (`TH-213`) offline.

## Rules

- Keep all checks offline and deterministic without network requests.
- Do not modify `.npmrc` exec keys (`script-shell`, `onload-script`, `browser`, `editor`).
- Use `allowed_hosts` only for owner-approved private package registries.
- Never bypass a `deny` or `ask` decision by weakening lockfile checks.