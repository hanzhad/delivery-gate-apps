#!/usr/bin/env python3
"""Update artifact URLs and checksums in apps/*/app.json, then rebuild index.json."""

from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import build_index  # noqa: E402

REPO_ROOT = SCRIPTS_DIR.parent
ARCHIVE_RE = re.compile(
    r"^([a-z0-9-]+)-(\d+\.\d+\.\d+(?:[-+][A-Za-z0-9.]+)?)-(windows-amd64|linux-amd64|darwin-arm64)\.(zip|tar\.gz)$"
)


def parse_checksums(paths: list[Path]) -> dict[tuple[str, str], tuple[str, str]]:
    """Return {(app_name, platform): (filename, sha256)}."""
    out: dict[tuple[str, str], tuple[str, str]] = {}
    for p in paths:
        for raw_line in p.read_text(encoding="utf-8").splitlines():
            line = raw_line.strip()
            if not line:
                continue
            digest, filename = line.split(None, 1)
            filename = filename.strip().lstrip("*")
            m = ARCHIVE_RE.match(filename)
            if not m:
                continue
            app_name, _ver, plat, _ext = m.groups()
            out[(app_name, plat)] = (filename, digest.lower())
    return out


def update_catalog(
    root: Path,
    *,
    version: str,
    repo: str,
    checksums: dict[tuple[str, str], tuple[str, str]],
) -> None:
    """Update apps/*/app.json release metadata and regenerate index.json."""
    clean_ver = version.lstrip("v")
    tag = f"v{clean_ver}"

    for app_json_path in sorted((root / "apps").glob("*/app.json")):
        app_name = app_json_path.parent.name
        manifest = json.loads(app_json_path.read_text(encoding="utf-8"))
        manifest["version"] = clean_ver

        for plat, art in manifest.get("artifacts", {}).items():
            ext = "zip" if plat.startswith("windows") else "tar.gz"
            default_file = f"{app_name}-{clean_ver}-{plat}.{ext}"
            filename, digest = checksums.get((app_name, plat), (default_file, art.get("sha256", "")))
            art["url"] = f"https://github.com/{repo}/releases/download/{tag}/{filename}"
            art["sha256"] = digest

        app_json_path.write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))

    build_index.write_index(root, repo=repo)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="Release version (e.g. 0.1.0).")
    parser.add_argument("--repo", default="hanzhad/delivery-gate-apps", help="GitHub owner/repo.")
    parser.add_argument("--checksums", nargs="+", required=True, help="SHA256SUMS file(s).")
    args = parser.parse_args(argv)

    parsed = parse_checksums([Path(p) for p in args.checksums])
    update_catalog(REPO_ROOT, version=args.version, repo=args.repo, checksums=parsed)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
