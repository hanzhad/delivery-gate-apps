# archive-ingress-guard

Inspects `.zip`, `.tar`, `.tar.gz`, and `.tgz` archive headers before extraction without writing files to disk (`TH-101`).

## What It Protects

- Zip-slip paths: rejects entries with `..` segments, leading slashes, Windows drive prefixes, or null bytes.
- Escaping links: rejects symlinks and hardlinks that target absolute paths or escape the archive root.
- Hidden and executable entries: flags `.git/`, `.vscode/`, `.cursor/`, `.claude/`, `.idea/`, `.github/workflows/`, `.mcp.json`, `.envrc`, `.npmrc`, and suspicious executable extensions.
- Archive bombs: rejects archives exceeding `max_entries` or `max_uncompressed_bytes`.
- Benign quoted text: allows commands such as `echo "tar -xf foo.tar.gz"`.

## Supported Extraction Commands

- `unzip`
- `tar`, `bsdtar`, `gtar` (with `-x` / `--extract`)
- `Expand-Archive`
- `7z`, `7za`, `7zz` (with `x` or `e`)

## Options

- `zip_slip_mode`: `"deny"` (default) or `"ask"`.
- `symlink_mode`: `"deny"` (default) or `"ask"`.
- `hidden_entry_mode`: `"ask"` (default) or `"deny"`.
- `bomb_mode`: `"deny"` (default) or `"ask"`.
- `max_entries`: integer maximum entry count (default `10000`).
- `max_uncompressed_bytes`: integer maximum total uncompressed bytes (default `524288000`).

## Install

```sh
delivery-gate app install -g archive-ingress-guard
```
