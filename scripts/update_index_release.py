#!/usr/bin/env python3
"""Update artifact URLs/checksums in app.json and index.json from release checksums."""

from __future__ import annotations

import argparse
import hashlib
import json
import re
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
ARCHIVE_RE = re.compile(
    r"^([a-z0-9-]+)-(\d+\.\d+\.\d+(?:[-+][A-Za-z0-9.]+)?)-(windows-amd64|linux-amd64|darwin-arm64)\.(zip|tar\.gz)$"
)


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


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
    clean_ver = version.lstrip("v")
    tag = f"v{clean_ver}"
    index_path = root / "index.json"
    index = json.loads(index_path.read_text(encoding="utf-8"))

    for app_name, app_entry in index["apps"].items():
        app_json_path = root / "apps" / app_name / "app.json"
        manifest = json.loads(app_json_path.read_text(encoding="utf-8"))
        manifest["version"] = clean_ver
        app_entry["version"] = clean_ver

        for plat, art in manifest.get("artifacts", {}).items():
            ext = "zip" if plat.startswith("windows") else "tar.gz"
            default_file = f"{app_name}-{clean_ver}-{plat}.{ext}"
            filename, digest = checksums.get((app_name, plat), (default_file, art.get("sha256", "")))
            art["url"] = f"https://github.com/{repo}/releases/download/{tag}/{filename}"
            art["sha256"] = digest
            app_entry["artifacts"][plat]["url"] = art["url"]
            app_entry["artifacts"][plat]["sha256"] = digest

        app_json_path.write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
        app_entry["manifest_sha256"] = _sha256(app_json_path)

    for preset_name, preset_entry in index.get("presets", {}).items():
        preset_path = root / "presets" / f"{preset_name}.json"
        preset_entry["sha256"] = _sha256(preset_path)

    index_path.write_bytes((json.dumps(index, indent=2) + "\n").encode("utf-8"))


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
