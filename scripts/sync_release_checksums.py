#!/usr/bin/env python3
"""Sync SHA256SUMS.txt release checksums to apps/*/app.json and rebuild index.json."""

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
DEFAULT_REPO = "hanzhad/delivery-gate-apps"

TAG_RE = re.compile(r"^v?(\d+\.\d+\.\d+(?:[-+][A-Za-z0-9.]+)?)$")
SHA256_RE = re.compile(r"^[0-9a-fA-F]{64}$")
ARCHIVE_RE = re.compile(
    r"^([a-z0-9-]+)-(\d+\.\d+\.\d+(?:[-+][A-Za-z0-9.]+)?)-(windows-amd64|linux-amd64|darwin-arm64)\.(zip|tar\.gz)$"
)


def normalize_tag(tag: str) -> tuple[str, str]:
    """Validate a release tag and return (v-prefixed tag, clean version)."""
    match = TAG_RE.match(tag.strip())
    if not match:
        raise ValueError(f"Invalid release tag: {tag!r}")
    version = match.group(1)
    return f"v{version}", version


def parse_checksums_file(
    path: Path, *, expected_version: str | None = None
) -> dict[tuple[str, str], tuple[str, str]]:
    """Parse and validate SHA256SUMS.txt into {(app_name, platform): (filename, sha256)}."""
    if not path.is_file():
        raise FileNotFoundError(f"Checksums file not found: {path}")

    entries: dict[tuple[str, str], tuple[str, str]] = {}
    for line_no, raw_line in enumerate(path.read_text(encoding="utf-8").splitlines(), start=1):
        line = raw_line.strip()
        if not line:
            continue
        parts = line.split(None, 1)
        if len(parts) != 2:
            raise ValueError(f"{path}:{line_no}: malformed checksum line")
        digest, raw_name = parts
        if not SHA256_RE.match(digest):
            raise ValueError(f"{path}:{line_no}: invalid SHA-256 digest {digest!r}")
        filename = raw_name.strip().lstrip("*")
        match = ARCHIVE_RE.match(filename)
        if not match:
            raise ValueError(f"{path}:{line_no}: invalid archive filename {filename!r}")
        app_name, version, plat, ext = match.groups()
        expected_ext = "zip" if plat.startswith("windows") else "tar.gz"
        if ext != expected_ext:
            raise ValueError(
                f"{path}:{line_no}: expected .{expected_ext} for {plat}, got {filename!r}"
            )
        if expected_version is not None and version != expected_version:
            raise ValueError(
                f"{path}:{line_no}: archive version {version!r} does not match {expected_version!r}"
            )
        key = (app_name, plat)
        if key in entries:
            raise ValueError(f"{path}:{line_no}: duplicate checksum entry for {app_name}/{plat}")
        entries[key] = (filename, digest.lower())

    if not entries:
        raise ValueError(f"{path}: no checksum entries found")
    return entries


def sync_release_checksums(
    root: Path,
    *,
    tag: str,
    checksums_path: Path,
    repo: str = DEFAULT_REPO,
    incremental: bool = False,
    preserve_app_versions: bool = False,
) -> list[Path]:
    """Validate checksums, update apps/*/app.json with LF endings, and rebuild index.json."""
    norm_tag, clean_ver = normalize_tag(tag)
    expected_version = None if preserve_app_versions else clean_ver
    checksums = parse_checksums_file(checksums_path, expected_version=expected_version)

    app_paths = sorted((root / "apps").glob("*/app.json"))
    if not app_paths:
        raise ValueError(f"No app manifests found under {root / 'apps'}")

    known_apps = {p.parent.name for p in app_paths}
    checksum_apps = {app_name for app_name, _plat in checksums}
    unknown = sorted(checksum_apps - known_apps)
    if unknown:
        raise ValueError(f"Unknown apps in checksums file: {', '.join(unknown)}")

    target_paths = (
        [p for p in app_paths if p.parent.name in checksum_apps]
        if incremental
        else app_paths
    )
    manifests: list[tuple[Path, dict[str, object]]] = []
    missing: list[str] = []
    for app_json_path in target_paths:
        app_name = app_json_path.parent.name
        manifest = json.loads(app_json_path.read_text(encoding="utf-8"))
        if build_index._is_pure_skill(manifest) or build_index._is_declarative_guard(manifest):
            manifests.append((app_json_path, manifest))
            continue
        artifacts = manifest.get("artifacts", {})
        if not isinstance(artifacts, dict) or not artifacts:
            raise ValueError(f"{app_json_path}: missing artifacts map")
        manifest_ver = str(manifest.get("version", "")).strip()
        if preserve_app_versions and not manifest_ver:
            raise ValueError(f"{app_json_path}: missing or empty version")
        for plat in sorted(artifacts):
            key = (app_name, plat)
            if key not in checksums:
                missing.append(f"{app_name}/{plat}")
                continue
            if preserve_app_versions:
                filename, _digest = checksums[key]
                match = ARCHIVE_RE.match(filename)
                archive_ver = match.group(2) if match else ""
                if archive_ver != manifest_ver:
                    raise ValueError(
                        f"{app_json_path}: archive version {archive_ver!r} for {filename!r} "
                        f"does not match manifest version {manifest_ver!r}"
                    )
        manifests.append((app_json_path, manifest))

    if missing:
        raise ValueError(f"Missing checksums for declared artifacts: {', '.join(missing)}")

    updated_paths: list[Path] = []
    for app_json_path, manifest in manifests:
        app_name = app_json_path.parent.name
        if not preserve_app_versions:
            manifest["version"] = clean_ver
        artifacts = manifest.get("artifacts")
        if isinstance(artifacts, dict) and artifacts:
            for plat, art in artifacts.items():
                filename, digest = checksums[(app_name, plat)]
                art["url"] = f"https://github.com/{repo}/releases/download/{norm_tag}/{filename}"
                art["sha256"] = digest
        rendered = json.dumps(manifest, indent=2) + "\n"
        app_json_path.write_bytes(rendered.encode("utf-8"))
        updated_paths.append(app_json_path)

    index_path = build_index.write_index(root, repo=repo)
    updated_paths.append(index_path)
    return updated_paths


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tag", required=True, help="Release tag (for example v0.3.1).")
    parser.add_argument(
        "--checksums",
        type=Path,
        required=True,
        help="Path to combined SHA256SUMS.txt file.",
    )
    parser.add_argument("--repo", default=DEFAULT_REPO, help="GitHub owner/repo.")
    parser.add_argument("--root", type=Path, default=REPO_ROOT, help="Repository root directory.")
    parser.add_argument(
        "--incremental",
        action="store_true",
        help="Update only apps present in SHA256SUMS.txt and preserve unchanged apps.",
    )
    parser.add_argument(
        "--preserve-app-versions",
        action="store_true",
        help="Preserve each app's own manifest version instead of overwriting with the tag version.",
    )
    args = parser.parse_args(argv)

    try:
        sync_release_checksums(
            args.root,
            tag=args.tag,
            checksums_path=args.checksums,
            repo=args.repo,
            incremental=args.incremental,
            preserve_app_versions=args.preserve_app_versions,
        )
    except (FileNotFoundError, ValueError) as err:
        print(f"error: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
