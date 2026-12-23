# archive-ingress-guard Rules

`archive-ingress-guard` inspects `.zip`, `.tar`, and `.tar.gz`/`.tgz` headers before extraction commands run (`TH-101`).

## Rules

- Do not extract archives that contain `..` traversal or absolute paths (zip-slip).
- Do not extract archives that contain symlinks or hardlinks escaping the extraction root.
- Review hidden `.git/`, `.vscode/`, `.cursor/`, `.claude/`, `.idea/`, `.mcp.json`, `.envrc`, `.npmrc`, or executable entries before extraction.
- Do not extract archives that exceed `max_entries` or `max_uncompressed_bytes`.
- Never extract archive files to disk during inspection.
