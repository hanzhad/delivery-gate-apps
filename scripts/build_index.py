#!/usr/bin/env python3
"""Compile index.json deterministically from apps/*/app.json and presets/*/preset.json."""

from __future__ import annotations

import argparse
import difflib
import hashlib
import json
import re
import sys
from pathlib import Path
from typing import Any, Mapping, Sequence

REPO_ROOT = Path(__file__).resolve().parents[1]
CATALOG_SCHEMA = 1
CATALOG_NAME = "official"
DEFAULT_REPO = "hanzhad/delivery-gate-apps"
DEFAULT_BRANCH = "main"
DEFAULT_GENERATED_AT = "2026-12-16T00:00:00Z"
DEFAULT_PRESETS = (
    "local-worktree-github",
    "agent-devcontainers-github",
    "github-autoreview",
)
DEFAULT_APPS = (
    "local-worktree",
    "agent-devcontainers-orchestrator",
    "github",
    "self-review",
    "auto-review",
    "antigravity",
)
DEFAULT_HARNESS = "antigravity"
FORBIDDEN_APP_INHERITANCE_KEYS = ("extends", "dependencies", "requires_apps")
TAG_RE = re.compile(r"^[a-z0-9]+(?:-[a-z0-9]+)*$")


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _validate_tags(raw_tags: Any, source: Path) -> list[str]:
    """Validate and return a non-empty list of lowercase slug tags."""
    if not isinstance(raw_tags, list) or not raw_tags:
        raise ValueError(f"Missing or empty tags in {source}")
    tags: list[str] = []
    for tag in raw_tags:
        if not isinstance(tag, str) or not TAG_RE.match(tag):
            raise ValueError(f"Invalid tag {tag!r} in {source}")
        if tag in tags:
            raise ValueError(f"Duplicate tag {tag!r} in {source}")
        tags.append(tag)
    return tags


def extract_readme_summary(readme_path: Path) -> str:
    """Return the first non-heading paragraph from a preset README.md file."""
    if not readme_path.is_file():
        raise ValueError(f"Missing preset README.md: {readme_path}")
    lines = readme_path.read_text(encoding="utf-8").splitlines()
    paragraph: list[str] = []
    for raw in lines:
        line = raw.strip()
        if not line:
            if paragraph:
                break
            continue
        if line.startswith("#"):
            if paragraph:
                break
            continue
        paragraph.append(line)
    summary = " ".join(paragraph).strip()
    if not summary:
        raise ValueError(f"Missing summary paragraph in {readme_path}")
    return summary


def derive_requires_apps(
    preset: dict[str, Any],
    *,
    presets_by_name: Mapping[str, dict[str, Any]] | None = None,
    catalog_name: str = CATALOG_NAME,
    preset_name: str | None = None,
) -> list[str]:
    """Derive required app identifiers in deterministic order from a v2 preset."""
    ordered: list[str] = []
    seen_presets: set[str] = set()
    if preset_name:
        seen_presets.add(preset_name)

    def _add(name: Any) -> None:
        if isinstance(name, str) and name and name not in ordered:
            ordered.append(name)

    def _visit(node: dict[str, Any], active: tuple[str, ...]) -> None:
        if presets_by_name is not None:
            for ref in node.get("presets", ()):
                if not isinstance(ref, dict):
                    continue
                ref_app = ref.get("app")
                ref_name = ref.get("name")
                if not isinstance(ref_name, str) or not ref_name:
                    continue
                if ref_app not in (None, "", catalog_name):
                    continue
                if ref_name in active:
                    cycle = " -> ".join([*active, ref_name])
                    raise ValueError(f"Preset inheritance cycle detected: {cycle}")
                if ref_name not in presets_by_name:
                    if ref_app == catalog_name:
                        raise ValueError(f"Unknown same-catalog preset {ref_name!r}")
                    continue
                if ref_name not in seen_presets:
                    seen_presets.add(ref_name)
                    _visit(presets_by_name[ref_name], (*active, ref_name))

        workspace = node.get("workspace")
        if isinstance(workspace, dict):
            _add(workspace.get("kind"))

        forge = node.get("forge")
        if isinstance(forge, dict):
            _add(forge.get("kind"))

        for tracker in node.get("trackers", ()):
            if isinstance(tracker, dict):
                _add(tracker.get("kind"))

        gates = node.get("gates")
        if isinstance(gates, dict):
            for reviewer in gates.get("reviewers", ()):
                if isinstance(reviewer, dict):
                    _add(reviewer.get("kind"))

        for hook in node.get("hooks", ()):
            if isinstance(hook, dict) and bool(hook.get("enabled", True)):
                _add(hook.get("app"))

    _visit(preset, (preset_name,) if preset_name else ())
    return ordered


def compile_index(
    root: Path,
    *,
    repo: str = DEFAULT_REPO,
    branch: str = DEFAULT_BRANCH,
    generated_at: str = DEFAULT_GENERATED_AT,
    default_presets: Sequence[str] = DEFAULT_PRESETS,
    default_apps: Sequence[str] = DEFAULT_APPS,
    default_harness: str = DEFAULT_HARNESS,
) -> dict[str, Any]:
    """Build the v1 catalog index dictionary from app manifests and preset directories."""
    apps_dir = root / "apps"
    presets_dir = root / "presets"

    apps: dict[str, Any] = {}
    for app_json_path in sorted(apps_dir.glob("*/app.json")):
        app_name = app_json_path.parent.name
        app_readme_path = app_json_path.parent / "README.md"
        if not app_readme_path.is_file() or not app_readme_path.read_text(encoding="utf-8").strip():
            raise ValueError(f"Missing or empty app README.md: {app_readme_path}")
        manifest = json.loads(app_json_path.read_text(encoding="utf-8"))
        forbidden = [key for key in FORBIDDEN_APP_INHERITANCE_KEYS if key in manifest]
        if forbidden:
            raise ValueError(
                f"App-to-app inheritance is forbidden in {app_json_path}: {', '.join(forbidden)}"
            )
        if manifest.get("name") != app_name:
            raise ValueError(
                f"App manifest name {manifest.get('name')!r} does not match directory {app_name!r}"
            )
        provides = list(manifest["provides"])
        kind = manifest.get("kind")
        if not isinstance(kind, str) or not kind.strip():
            raise ValueError(f"Missing or empty kind in {app_json_path}")
        if kind not in provides:
            raise ValueError(
                f"App kind {kind!r} must match one of provides {provides!r} in {app_json_path}"
            )
        summary = manifest.get("summary")
        if not isinstance(summary, str) or not summary.strip():
            raise ValueError(f"Missing or empty summary in {app_json_path}")
        tags = _validate_tags(manifest.get("tags"), app_json_path)
        agent = manifest.get("agent")
        prerequisites = list(agent.get("prerequisites", [])) if isinstance(agent, dict) else []
        apps[app_name] = {
            "version": manifest["version"],
            "api_version": manifest["api_version"],
            "kind": kind,
            "provides": provides,
            "aliases": list(manifest.get("aliases", [])),
            "summary": summary,
            "tags": tags,
            "readme": f"apps/{app_name}/README.md",
            "prerequisites": prerequisites,
            "manifest_url": f"https://raw.githubusercontent.com/{repo}/{branch}/apps/{app_name}/app.json",
            "manifest_sha256": _sha256(app_json_path),
            "artifacts": manifest["artifacts"],
        }

    flat_presets = sorted(presets_dir.glob("*.json"))
    if flat_presets:
        names = ", ".join(p.name for p in flat_presets)
        raise ValueError(f"Flat preset files are not allowed; use presets/<name>/preset.json: {names}")

    raw_presets: dict[str, tuple[Path, Path, dict[str, Any]]] = {}
    for preset_dir in sorted(p for p in presets_dir.iterdir() if p.is_dir()):
        preset_name = preset_dir.name
        preset_json_path = preset_dir / "preset.json"
        readme_path = preset_dir / "README.md"
        if not preset_json_path.is_file():
            raise ValueError(f"Missing preset.json in {preset_dir}")
        if not readme_path.is_file():
            raise ValueError(f"Missing README.md in {preset_dir}")
        preset_data = json.loads(preset_json_path.read_text(encoding="utf-8"))
        raw_presets[preset_name] = (preset_json_path, readme_path, preset_data)

    presets_by_name = {name: item[2] for name, item in raw_presets.items()}
    presets: dict[str, Any] = {}
    for preset_name, (preset_json_path, readme_path, preset_data) in raw_presets.items():
        tags = _validate_tags(preset_data.get("tags"), preset_json_path)
        presets[preset_name] = {
            "version": preset_data["version"],
            "summary": extract_readme_summary(readme_path),
            "tags": tags,
            "readme": f"presets/{preset_name}/README.md",
            "requires_apps": derive_requires_apps(
                preset_data,
                presets_by_name=presets_by_name,
                catalog_name=CATALOG_NAME,
                preset_name=preset_name,
            ),
            "url": f"https://raw.githubusercontent.com/{repo}/{branch}/presets/{preset_name}/preset.json",
            "sha256": _sha256(preset_json_path),
        }

    missing_defaults = [name for name in default_presets if name not in presets]
    if missing_defaults:
        raise ValueError(f"Missing default preset(s): {', '.join(missing_defaults)}")
    missing_apps = [name for name in default_apps if name not in apps]
    if missing_apps:
        raise ValueError(f"Missing default app(s): {', '.join(missing_apps)}")
    if default_harness and default_harness not in apps:
        raise ValueError(f"Missing default harness: {default_harness}")

    return {
        "schema": CATALOG_SCHEMA,
        "name": CATALOG_NAME,
        "generated_at": generated_at,
        "default_presets": list(default_presets),
        "default_apps": list(default_apps),
        "default_harness": default_harness,
        "apps": apps,
        "presets": presets,
    }


def render_index(index: dict[str, Any]) -> str:
    """Serialize index dictionary as formatted UTF-8 JSON with a trailing LF."""
    return json.dumps(index, indent=2) + "\n"


def write_index(
    root: Path,
    *,
    repo: str = DEFAULT_REPO,
    branch: str = DEFAULT_BRANCH,
    generated_at: str = DEFAULT_GENERATED_AT,
    default_presets: Sequence[str] = DEFAULT_PRESETS,
) -> Path:
    """Compile and write index.json with LF line endings."""
    index = compile_index(
        root,
        repo=repo,
        branch=branch,
        generated_at=generated_at,
        default_presets=default_presets,
    )
    index_path = root / "index.json"
    index_path.write_bytes(render_index(index).encode("utf-8"))
    return index_path


def check_index(
    root: Path,
    *,
    repo: str = DEFAULT_REPO,
    branch: str = DEFAULT_BRANCH,
    generated_at: str = DEFAULT_GENERATED_AT,
    default_presets: Sequence[str] = DEFAULT_PRESETS,
) -> tuple[bool, str]:
    """Check whether index.json on disk matches the compiled output."""
    expected_text = render_index(
        compile_index(
            root,
            repo=repo,
            branch=branch,
            generated_at=generated_at,
            default_presets=default_presets,
        )
    )
    index_path = root / "index.json"
    if not index_path.is_file():
        return False, "index.json is missing. Run python3 scripts/build_index.py."
    actual_bytes = index_path.read_bytes()
    expected_bytes = expected_text.encode("utf-8")
    if actual_bytes == expected_bytes:
        return True, ""
    if b"\r\n" in actual_bytes:
        return False, "index.json uses CRLF line endings. Run python3 scripts/build_index.py."
    actual_text = actual_bytes.decode("utf-8")
    diff = "".join(
        difflib.unified_diff(
            actual_text.splitlines(keepends=True),
            expected_text.splitlines(keepends=True),
            fromfile="index.json (on disk)",
            tofile="index.json (compiled)",
        )
    )
    return False, f"index.json is out of sync. Run python3 scripts/build_index.py.\n{diff}"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--check",
        action="store_true",
        help="Verify index.json matches the compiled output without writing.",
    )
    parser.add_argument("--root", type=Path, default=REPO_ROOT, help="Repository root directory.")
    parser.add_argument("--repo", default=DEFAULT_REPO, help="GitHub owner/repo.")
    parser.add_argument("--branch", default=DEFAULT_BRANCH, help="Git branch for raw URLs.")
    parser.add_argument(
        "--generated-at",
        default=DEFAULT_GENERATED_AT,
        help="Deterministic ISO-8601 UTC timestamp.",
    )
    args = parser.parse_args(argv)

    try:
        if args.check:
            ok, message = check_index(
                args.root,
                repo=args.repo,
                branch=args.branch,
                generated_at=args.generated_at,
            )
            if not ok:
                print(message, file=sys.stderr)
                return 1
            return 0
        write_index(
            args.root,
            repo=args.repo,
            branch=args.branch,
            generated_at=args.generated_at,
        )
        return 0
    except ValueError as err:
        print(f"error: {err}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
