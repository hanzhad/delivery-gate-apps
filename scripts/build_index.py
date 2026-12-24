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
DEFAULT_PRESETS = ("github-default",)
DEFAULT_GLOBAL_PRESETS: tuple[str, ...] = ("host-security-basic",)
DEFAULT_GLOBAL_DISABLED_PRESETS: tuple[str, ...] = ("host-security-strict",)
FORBIDDEN_DEFAULT_GLOBAL_APPS = frozenset({"host-barrier", "coordinator-barrier"})
DEFAULT_APPS = ("github", "check-run", "pr-policy")
DEFAULT_HARNESS = "antigravity"
MAX_PRESET_DEPTH = 3
DOC_FILES = ("AGENTS.md", "SKILL.md")
VALID_SCOPES = frozenset({"global", "project"})
VALID_GUARD_BARRIERS = frozenset(
    {"host_checkout_write", "coordinator_mutating_tools", "engine_perimeter"}
)
SKILL_TOP_FILES = frozenset({"app.json", "README.md", "SKILL.md", "AGENTS.md"})
SKILL_STATIC_DIRS = frozenset({"references", "templates", "assets"})
FORBIDDEN_SKILL_EXTENSIONS = frozenset(
    {
        ".sh",
        ".bash",
        ".zsh",
        ".ps1",
        ".bat",
        ".cmd",
        ".exe",
        ".dll",
        ".so",
        ".dylib",
        ".py",
        ".pyc",
        ".js",
        ".mjs",
        ".cjs",
        ".ts",
        ".rb",
        ".pl",
        ".php",
        ".go",
        ".rs",
        ".wasm",
        ".bin",
    }
)
FORBIDDEN_MAGIC_PREFIXES = (
    b"#!",
    b"\x7fELF",
    b"MZ",
    b"\xfe\xed\xfa\xce",
    b"\xfe\xed\xfa\xcf",
    b"\xcf\xfa\xed\xfe",
    b"\xca\xfe\xba\xbe",
)
MAX_AGENTS_MD_BYTES = 24 * 1024
MAX_SKILL_STATIC_FILE_BYTES = 512 * 1024
MAX_SKILL_STATIC_TOTAL_BYTES = 2 * 1024 * 1024
FORBIDDEN_APP_INHERITANCE_KEYS = ("extends", "dependencies", "requires_apps")
LEGACY_V2_PRESET_KEYS = frozenset({"workspace", "forge", "trackers", "gates", "hooks"})
ALLOWED_V4_PRESET_KEYS = frozenset(
    {
        "version",
        "tags",
        "presets",
        "roles",
        "apps",
        "path_rules",
        "replaces_guidance",
        "suppress_guidance",
    }
)
TAG_RE = re.compile(r"^[a-z0-9]+(?:-[a-z0-9]+)*$")
IDENT_RE = re.compile(r"^[A-Za-z0-9._-]+$")


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _validate_doc_file(path: Path) -> str:
    """Validate an optional app or preset doc file (AGENTS.md / SKILL.md) and return its sha256."""
    if path.is_symlink():
        raise ValueError(f"Symlink is forbidden for {path}")
    if not path.is_file():
        raise ValueError(f"Doc path is not a regular file: {path}")
    raw = path.read_bytes()
    if b"\r\n" in raw:
        raise ValueError(f"CRLF line endings are forbidden in {path}")
    if not raw.decode("utf-8").strip():
        raise ValueError(f"Empty doc file: {path}")
    return hashlib.sha256(raw).hexdigest()


def _validate_preset_guidance(preset_data: Mapping[str, Any], source: Path) -> None:
    """Validate optional replaces_guidance and suppress_guidance fields in a v4 preset."""
    if "replaces_guidance" in preset_data and not isinstance(preset_data["replaces_guidance"], bool):
        raise ValueError(f"Invalid replaces_guidance in {source}: must be boolean")
    if "suppress_guidance" not in preset_data:
        return
    raw_suppress = preset_data["suppress_guidance"]
    if not isinstance(raw_suppress, list):
        raise ValueError(f"Invalid suppress_guidance in {source}: must be a list")
    for ref in raw_suppress:
        if not isinstance(ref, str) or ref.count("/") != 1:
            raise ValueError(f"Invalid suppress_guidance ref {ref!r} in {source}")
        provider, name = ref.split("/", 1)
        for seg in (provider, name):
            if not seg or seg in (".", "..") or not IDENT_RE.match(seg):
                raise ValueError(f"Invalid suppress_guidance ref {ref!r} in {source}")


def _validate_manifest_files(app_dir: Path, manifest: Mapping[str, Any], source: Path) -> dict[str, str]:
    """Verify optional manifest['files'] entries and return normalized {rel: sha256}."""
    raw_files = manifest.get("files")
    if raw_files is None:
        return {}
    if not isinstance(raw_files, Mapping):
        raise ValueError(f"Invalid files mapping in {source}")
    verified: dict[str, str] = {}
    base = app_dir.resolve()
    for rel, exp in raw_files.items():
        if (
            not isinstance(rel, str)
            or not rel
            or rel.startswith("/")
            or "\\" in rel
            or any(part in ("", ".", "..") for part in rel.split("/"))
        ):
            raise ValueError(f"Invalid file path {rel!r} in {source}")
        if not isinstance(exp, str) or not re.fullmatch(r"[0-9a-fA-F]{64}", exp):
            raise ValueError(f"Invalid sha256 for {rel!r} in {source}")
        target = app_dir / rel
        if target.is_symlink() or not target.is_file():
            raise ValueError(f"Missing or symlinked file {rel!r} in {source}")
        if base not in target.resolve().parents:
            raise ValueError(f"Path traversal {rel!r} in {source}")
        actual = _sha256(target)
        if actual != exp.lower():
            raise ValueError(f"sha256 mismatch for {rel!r} in {source}")
        verified[rel] = actual
    return verified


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


def _validate_scopes(manifest: Mapping[str, Any], source: Path) -> list[str] | None:
    """Validate optional app scopes and return them when present."""
    if "scopes" not in manifest:
        return None
    raw_scopes = manifest["scopes"]
    if not isinstance(raw_scopes, list) or not raw_scopes:
        raise ValueError(f"Invalid scopes in {source}: must be a non-empty list")
    scopes: list[str] = []
    for scope in raw_scopes:
        if not isinstance(scope, str) or scope not in VALID_SCOPES:
            raise ValueError(f"Invalid scope {scope!r} in {source}")
        if scope in scopes:
            raise ValueError(f"Duplicate scope {scope!r} in {source}")
        scopes.append(scope)
    return scopes


def _is_pure_skill(manifest: Mapping[str, Any]) -> bool:
    """Return True when the manifest declares a pure skill app."""
    kind = manifest.get("kind")
    provides = manifest.get("provides")
    return kind == "skill" or (isinstance(provides, list) and provides == ["skill"])


def _validate_optional_bool(manifest: Mapping[str, Any], key: str, source: Path) -> bool:
    """Validate an optional boolean manifest flag and default to False."""
    if key not in manifest:
        return False
    value = manifest[key]
    if not isinstance(value, bool):
        raise ValueError(f"Invalid {key} in {source}: must be boolean")
    return value


def _validate_guard_barriers(manifest: Mapping[str, Any], source: Path) -> None:
    """Validate optional guard.barriers entries against the supported barrier allowlist."""
    guard = manifest.get("guard")
    if not isinstance(guard, Mapping) or "barriers" not in guard:
        return
    barriers = guard["barriers"]
    if not isinstance(barriers, list) or not barriers:
        raise ValueError(f"Invalid guard.barriers in {source}: must be a non-empty list")
    seen: set[str] = set()
    for barrier in barriers:
        if not isinstance(barrier, str) or barrier not in VALID_GUARD_BARRIERS:
            raise ValueError(f"Invalid guard barrier {barrier!r} in {source}")
        if barrier in seen:
            raise ValueError(f"Duplicate guard barrier {barrier!r} in {source}")
        seen.add(barrier)


def _is_declarative_guard(manifest: Mapping[str, Any]) -> bool:
    """Return True when the manifest declares a declarative-only guard app."""
    if manifest.get("kind") != "guard" or manifest.get("provides") != ["guard"]:
        return False
    if manifest.get("command") or manifest.get("entrypoint"):
        return False
    guard = manifest.get("guard")
    if not isinstance(guard, Mapping):
        return False
    ask_rules = guard.get("ask_rules")
    barriers = guard.get("barriers")
    has_ask_rules = isinstance(ask_rules, list) and len(ask_rules) > 0
    has_barriers = isinstance(barriers, list) and len(barriers) > 0
    return has_ask_rules or has_barriers


def _validate_pure_skill_manifest(manifest: Mapping[str, Any], source: Path) -> None:
    """Enforce zero-code manifest rules for pure skill apps."""
    if manifest.get("kind") != "skill" or manifest.get("provides") != ["skill"]:
        raise ValueError(f"Pure skill app cannot combine executable roles in {source}")
    for key in ("command", "default_hooks", "mcp_tools", "guard"):
        if key in manifest:
            raise ValueError(f"Forbidden key {key!r} in pure skill manifest {source}")
    if "entrypoint" in manifest and manifest["entrypoint"] not in (None, ""):
        raise ValueError(f"Forbidden non-empty entrypoint in pure skill manifest {source}")
    if "artifacts" in manifest:
        raw_art = manifest["artifacts"]
        if not isinstance(raw_art, Mapping) or len(raw_art) > 0:
            raise ValueError(f"Forbidden non-empty artifacts in pure skill manifest {source}")
    for key in ("env_allowlist", "env_prefixes"):
        if key in manifest:
            raw_env = manifest[key]
            if not isinstance(raw_env, list) or len(raw_env) > 0:
                raise ValueError(f"Forbidden non-empty {key!r} in pure skill manifest {source}")


def _validate_and_hash_skill_tree(app_dir: Path, source: Path) -> dict[str, str]:
    """Validate zero-code file rules for a pure skill directory and hash all skill files."""
    files: dict[str, str] = {}
    has_doc = False

    def _check_regular_file(path: Path) -> bytes:
        if path.is_symlink():
            raise ValueError(f"Symlink is forbidden in pure skill app: {path}")
        if not path.is_file():
            raise ValueError(f"Non-regular file is forbidden in pure skill app: {path}")
        if path.stat().st_mode & 0o111:
            raise ValueError(f"Executable permission bit is forbidden in pure skill app: {path}")
        if path.suffix.lower() in FORBIDDEN_SKILL_EXTENSIONS:
            raise ValueError(f"Forbidden file extension {path.suffix!r} in pure skill app: {path}")
        raw = path.read_bytes()
        if any(raw.startswith(magic) for magic in FORBIDDEN_MAGIC_PREFIXES):
            raise ValueError(f"Forbidden executable or shebang magic bytes in pure skill app: {path}")
        return raw

    for child in sorted(app_dir.iterdir()):
        if child.is_symlink():
            raise ValueError(f"Symlink is forbidden in pure skill app: {child}")
        if child.is_dir():
            if child.name not in SKILL_STATIC_DIRS:
                raise ValueError(f"Unexpected top-level directory {child.name!r} in {source}")
        elif child.is_file():
            if child.name not in SKILL_TOP_FILES:
                raise ValueError(f"Unexpected top-level file {child.name!r} in {source}")
            if child.stat().st_mode & 0o111:
                raise ValueError(f"Executable permission bit is forbidden in pure skill app: {child}")
        else:
            raise ValueError(f"Non-regular entry {child.name!r} in pure skill app {source}")

    for doc_name in DOC_FILES:
        doc_path = app_dir / doc_name
        if doc_path.exists() or doc_path.is_symlink():
            raw = _check_regular_file(doc_path)
            digest = _validate_doc_file(doc_path)
            if doc_name == "AGENTS.md" and len(raw) > MAX_AGENTS_MD_BYTES:
                raise ValueError(
                    f"AGENTS.md exceeds {MAX_AGENTS_MD_BYTES} bytes ({len(raw)}) in {source}"
                )
            files[doc_name] = digest
            has_doc = True

    if not has_doc:
        raise ValueError(f"Pure skill app must include SKILL.md or AGENTS.md: {source}")

    total_static_bytes = 0

    def _walk_static(dir_path: Path) -> None:
        nonlocal total_static_bytes
        for entry in sorted(dir_path.iterdir()):
            if entry.is_symlink():
                raise ValueError(f"Symlink is forbidden in pure skill app: {entry}")
            if entry.is_dir():
                _walk_static(entry)
            elif entry.is_file():
                raw = _check_regular_file(entry)
                if len(raw) > MAX_SKILL_STATIC_FILE_BYTES:
                    raise ValueError(
                        f"Static file exceeds {MAX_SKILL_STATIC_FILE_BYTES} bytes: {entry}"
                    )
                total_static_bytes += len(raw)
                if total_static_bytes > MAX_SKILL_STATIC_TOTAL_BYTES:
                    raise ValueError(
                        f"Total static files exceed {MAX_SKILL_STATIC_TOTAL_BYTES} bytes in {source}"
                    )
                rel = entry.relative_to(app_dir).as_posix()
                files[rel] = hashlib.sha256(raw).hexdigest()
            else:
                raise ValueError(f"Non-regular entry is forbidden in pure skill app: {entry}")

    for static_name in sorted(SKILL_STATIC_DIRS):
        static_dir = app_dir / static_name
        if static_dir.exists():
            _walk_static(static_dir)

    return dict(sorted(files.items()))


def extract_readme_summary(readme_path: Path) -> str:
    """Return the first non-heading paragraph from a preset README.md file."""
    if readme_path.is_file() is False:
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
    apps_by_name: Mapping[str, Mapping[str, Any]] | None = None,
    catalog_name: str = CATALOG_NAME,
    preset_name: str | None = None,
) -> list[str]:
    """Derive required app identifiers in deterministic order from a v3 (or v2) preset."""
    instances: dict[str, tuple[str, bool, list[str]]] = {}
    extra_apps: list[str] = []
    seen_presets: set[str] = set()
    if preset_name:
        seen_presets.add(preset_name)

    def _add_extra(name: Any) -> None:
        if isinstance(name, str):
            cleaned = name.strip()
            if cleaned and cleaned not in extra_apps:
                extra_apps.append(cleaned)

    def _collect_hooks(raw_hooks: Any, default_app: str) -> list[str]:
        out: list[str] = []
        if not isinstance(raw_hooks, Sequence) or isinstance(raw_hooks, (str, bytes)):
            return out
        for hook in raw_hooks:
            if isinstance(hook, Mapping) and bool(hook.get("enabled", True)):
                hk_app = str(hook.get("app") or default_app).strip()
                if hk_app and hk_app not in out:
                    out.append(hk_app)
        return out

    def _visit(node: dict[str, Any], active: tuple[str, ...]) -> None:
        if presets_by_name is not None:
            for ref in node.get("presets", ()):
                if not isinstance(ref, Mapping):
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
                if len(active) > MAX_PRESET_DEPTH:
                    raise ValueError(f"Preset inheritance depth > {MAX_PRESET_DEPTH}: {ref_name!r}")
                if ref_name not in presets_by_name:
                    if ref_app == catalog_name:
                        raise ValueError(f"Unknown same-catalog preset {ref_name!r}")
                    continue
                if ref_name not in seen_presets:
                    seen_presets.add(ref_name)
                    _visit(presets_by_name[ref_name], (*active, ref_name))

        roles = node.get("roles")
        if isinstance(roles, Mapping) and apps_by_name is not None:
            disabled_roles = {
                str(rname)
                for rname, rcfg in roles.items()
                if isinstance(rcfg, Mapping) and rcfg.get("enabled") is False
            }
            if disabled_roles:
                for inst_id, (app_name, enabled, hook_apps) in list(instances.items()):
                    if not enabled:
                        continue
                    provides = set((apps_by_name.get(app_name) or {}).get("provides") or ())
                    if provides & disabled_roles:
                        instances[inst_id] = (app_name, False, [])

        raw_apps = node.get("apps")
        if isinstance(raw_apps, Mapping):
            for inst_id, entry in raw_apps.items():
                if not isinstance(entry, Mapping):
                    continue
                prev = instances.get(inst_id)
                app_name = str(entry.get("app") or (prev[0] if prev else inst_id)).strip()
                if not app_name:
                    continue
                enabled = entry.get("enabled", prev[1] if prev else True)
                if enabled is False or not bool(enabled):
                    instances[inst_id] = (app_name, False, [])
                    continue
                hook_apps = list(prev[2]) if prev else []
                for hk_app in _collect_hooks(entry.get("hooks"), app_name):
                    if hk_app not in hook_apps:
                        hook_apps.append(hk_app)
                instances[inst_id] = (app_name, True, hook_apps)

        raw_path_rules = node.get("path_rules")
        if isinstance(raw_path_rules, Sequence) and not isinstance(raw_path_rules, (str, bytes)):
            for rule in raw_path_rules:
                if not isinstance(rule, Mapping) or rule.get("enabled") is False:
                    continue
                rule_apps = rule.get("apps")
                if not isinstance(rule_apps, Mapping):
                    continue
                for inst_id, entry in rule_apps.items():
                    if not isinstance(entry, Mapping):
                        continue
                    if entry.get("enabled", True) is False or not bool(entry.get("enabled", True)):
                        continue
                    prev = instances.get(inst_id)
                    app_name = str(entry.get("app") or (prev[0] if prev else inst_id)).strip()
                    _add_extra(app_name)
                    for hk_app in _collect_hooks(entry.get("hooks"), app_name):
                        _add_extra(hk_app)

        for hook in node.get("hooks", ()):
            if isinstance(hook, Mapping) and bool(hook.get("enabled", True)):
                _add_extra(hook.get("app"))

        if node.get("version") != 4:
            workspace = node.get("workspace")
            if isinstance(workspace, Mapping):
                _add_extra(workspace.get("kind"))

            forge = node.get("forge")
            if isinstance(forge, Mapping):
                _add_extra(forge.get("kind"))

            for tracker in node.get("trackers", ()):
                if isinstance(tracker, Mapping):
                    _add_extra(tracker.get("kind"))

            gates = node.get("gates")
            if isinstance(gates, Mapping):
                for reviewer in gates.get("reviewers", ()):
                    if isinstance(reviewer, Mapping):
                        _add_extra(reviewer.get("kind"))

    _visit(preset, (preset_name,) if preset_name else ())
    ordered: list[str] = []

    def _emit(name: str) -> None:
        if name and name not in ordered:
            ordered.append(name)

    for app_name, enabled, hook_apps in instances.values():
        if not enabled:
            continue
        _emit(app_name)
        for hk_app in hook_apps:
            _emit(hk_app)
    for app_name in extra_apps:
        _emit(app_name)
    return ordered


def derive_optional_apps(preset: Mapping[str, Any]) -> list[str]:
    """Derive disabled app identifiers in deterministic order from a preset."""
    ordered: list[str] = []
    raw_apps = preset.get("apps")
    if not isinstance(raw_apps, Mapping):
        return ordered
    for inst_id, entry in raw_apps.items():
        if not isinstance(entry, Mapping):
            continue
        if entry.get("enabled") is not False:
            continue
        app_name = str(entry.get("app") or inst_id).strip()
        if app_name and app_name not in ordered:
            ordered.append(app_name)
    return ordered


def compile_index(
    root: Path,
    *,
    repo: str = DEFAULT_REPO,
    branch: str = DEFAULT_BRANCH,
    generated_at: str = DEFAULT_GENERATED_AT,
    default_presets: Sequence[str] = DEFAULT_PRESETS,
    default_global_presets: Sequence[str] = DEFAULT_GLOBAL_PRESETS,
    default_global_disabled_presets: Sequence[str] = DEFAULT_GLOBAL_DISABLED_PRESETS,
    default_apps: Sequence[str] = DEFAULT_APPS,
    default_harness: str = DEFAULT_HARNESS,
) -> dict[str, Any]:
    """Build the v1 catalog index dictionary from app manifests and preset directories."""
    apps_dir = root / "apps"
    presets_dir = root / "presets"

    apps: dict[str, Any] = {}
    for app_json_path in sorted(apps_dir.glob("*/app.json")):
        app_dir = app_json_path.parent
        app_name = app_dir.name
        app_readme_path = app_dir / "README.md"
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
        scopes = _validate_scopes(manifest, app_json_path)
        is_default = _validate_optional_bool(manifest, "default", app_json_path)
        is_required = _validate_optional_bool(manifest, "required", app_json_path)
        _validate_guard_barriers(manifest, app_json_path)
        pure_skill = _is_pure_skill(manifest)
        if pure_skill:
            _validate_pure_skill_manifest(manifest, app_json_path)
            app_files = _validate_manifest_files(app_dir, manifest, app_json_path)
            app_files.update(_validate_and_hash_skill_tree(app_dir, app_json_path))
            artifacts = manifest.get("artifacts") or {}
        elif _is_declarative_guard(manifest):
            raw_art = manifest.get("artifacts")
            if raw_art is not None and (not isinstance(raw_art, Mapping) or len(raw_art) > 0):
                raise ValueError(
                    f"Declarative guard app must not declare artifacts in {app_json_path}"
                )
            app_files = _validate_manifest_files(app_dir, manifest, app_json_path)
            for doc_name in DOC_FILES:
                doc_path = app_dir / doc_name
                if doc_path.exists() or doc_path.is_symlink():
                    app_files[doc_name] = _validate_doc_file(doc_path)
            artifacts = {}
        else:
            app_files = _validate_manifest_files(app_dir, manifest, app_json_path)
            for doc_name in DOC_FILES:
                doc_path = app_dir / doc_name
                if doc_path.exists() or doc_path.is_symlink():
                    app_files[doc_name] = _validate_doc_file(doc_path)
            artifacts = manifest["artifacts"]
        agent = manifest.get("agent")
        prerequisites = list(agent.get("prerequisites", [])) if isinstance(agent, dict) else []
        app_entry: dict[str, Any] = {
            "version": manifest["version"],
            "api_version": manifest["api_version"],
            "kind": kind,
            "provides": provides,
            "aliases": list(manifest.get("aliases", [])),
            "default": is_default,
            "required": is_required,
            "summary": summary,
            "tags": tags,
            "readme": f"apps/{app_name}/README.md",
            "prerequisites": prerequisites,
            "manifest_url": f"https://raw.githubusercontent.com/{repo}/{branch}/apps/{app_name}/app.json",
            "manifest_sha256": _sha256(app_json_path),
            "files": dict(sorted(app_files.items())),
            "artifacts": artifacts,
        }
        if scopes is not None:
            app_entry["scopes"] = scopes
        capabilities = manifest.get("capabilities")
        if capabilities is not None:
            if kind == "skill":
                raise ValueError(f"Pure skill app must not declare capabilities in {app_json_path}")
            if not isinstance(capabilities, list) or not all(
                isinstance(cap, str) and cap for cap in capabilities
            ):
                raise ValueError(f"Invalid capabilities in {app_json_path}")
            app_entry["capabilities"] = list(capabilities)
        requires_capabilities = manifest.get("requires_capabilities")
        if requires_capabilities is not None:
            if kind != "skill":
                raise ValueError(f"requires_capabilities is only allowed on kind='skill' in {app_json_path}")
            if not isinstance(requires_capabilities, list):
                raise ValueError(f"Invalid requires_capabilities in {app_json_path}")
            seen_caps: set[str] = set()
            for cap in requires_capabilities:
                if not isinstance(cap, str) or not re.fullmatch(r"[a-z][a-z0-9_]*", cap):
                    raise ValueError(f"Invalid requires_capabilities entry {cap!r} in {app_json_path}")
                if cap in seen_caps:
                    raise ValueError(f"Duplicate requires_capabilities entry {cap!r} in {app_json_path}")
                seen_caps.add(cap)
            app_entry["requires_capabilities"] = list(requires_capabilities)
        migration = manifest.get("migration")
        if migration is not None:
            if not isinstance(migration, Mapping):
                raise ValueError(f"Invalid migration in {app_json_path}")
            app_entry["migration"] = dict(migration)
        apps[app_name] = app_entry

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
        if preset_data.get("version") != 4:
            raise ValueError(
                f"Preset {preset_json_path} must declare version 4 (got {preset_data.get('version')!r})"
            )
        bad_legacy = sorted(LEGACY_V2_PRESET_KEYS & set(preset_data))
        if bad_legacy:
            raise ValueError(
                f"Legacy v1/v2 keys are forbidden in v4 preset {preset_json_path}: {', '.join(bad_legacy)}"
            )
        if "pr_gate_required" in preset_data:
            raise ValueError(
                f"pr_gate_required was removed in v4 preset {preset_json_path}; enable/override specific apps instead"
            )
        unknown_keys = sorted(set(preset_data) - ALLOWED_V4_PRESET_KEYS)
        if unknown_keys:
            raise ValueError(
                f"Unsupported keys in v4 preset {preset_json_path}: {', '.join(unknown_keys)}"
            )
        _validate_preset_guidance(preset_data, preset_json_path)
        raw_presets[preset_name] = (preset_json_path, readme_path, preset_data)

    presets_by_name = {name: item[2] for name, item in raw_presets.items()}
    default_global_set = set(default_global_presets)
    default_global_disabled_set = set(default_global_disabled_presets)
    presets: dict[str, Any] = {}
    for preset_name, (preset_json_path, readme_path, preset_data) in raw_presets.items():
        tags = _validate_tags(preset_data.get("tags"), preset_json_path)
        optional_apps = derive_optional_apps(preset_data)
        preset_entry: dict[str, Any] = {
            "version": preset_data["version"],
            "summary": extract_readme_summary(readme_path),
            "tags": tags,
            "default_global": preset_name in default_global_set,
            "default_global_disabled": preset_name in default_global_disabled_set,
            "readme": f"presets/{preset_name}/README.md",
            "requires_apps": derive_requires_apps(
                preset_data,
                presets_by_name=presets_by_name,
                apps_by_name=apps,
                catalog_name=CATALOG_NAME,
                preset_name=preset_name,
            ),
            "url": f"https://raw.githubusercontent.com/{repo}/{branch}/presets/{preset_name}/preset.json",
            "sha256": _sha256(preset_json_path),
        }
        if optional_apps:
            preset_entry["optional_apps"] = optional_apps
        agents_md_path = preset_json_path.parent / "AGENTS.md"
        if agents_md_path.exists() or agents_md_path.is_symlink():
            preset_entry["agents_md_url"] = (
                f"https://raw.githubusercontent.com/{repo}/{branch}/presets/{preset_name}/AGENTS.md"
            )
            preset_entry["agents_md_sha256"] = _validate_doc_file(agents_md_path)
        presets[preset_name] = preset_entry

    required_apps = [name for name, entry in apps.items() if entry["required"]]
    effective_default_apps = [name for name, entry in apps.items() if entry["default"]]
    for name in default_apps:
        if name not in effective_default_apps:
            effective_default_apps.append(name)

    missing_defaults = [name for name in default_presets if name not in presets]
    if missing_defaults:
        raise ValueError(f"Missing default preset(s): {', '.join(missing_defaults)}")
    def _validate_global_preset_apps(label: str, preset_names: Sequence[str]) -> None:
        for preset_name in preset_names:
            preset_entry = presets[preset_name]
            referenced_apps = [
                *preset_entry["requires_apps"],
                *preset_entry.get("optional_apps", ()),
            ]
            for app_name in referenced_apps:
                if app_name in FORBIDDEN_DEFAULT_GLOBAL_APPS:
                    raise ValueError(
                        f"{label} {preset_name!r} must not reference barrier app {app_name!r}"
                    )
                if app_name not in apps:
                    raise ValueError(
                        f"{label} {preset_name!r} references unknown app {app_name!r}"
                    )
                app_scopes = apps[app_name].get("scopes")
                if not isinstance(app_scopes, list) or "global" not in app_scopes:
                    raise ValueError(
                        f"{label} {preset_name!r} references app {app_name!r} without 'global' scope"
                    )

    missing_global_defaults = [name for name in default_global_presets if name not in presets]
    if missing_global_defaults:
        raise ValueError(
            f"Missing default global preset(s): {', '.join(missing_global_defaults)}"
        )
    missing_global_disabled = [
        name for name in default_global_disabled_presets if name not in presets
    ]
    if missing_global_disabled:
        raise ValueError(
            f"Missing default global disabled preset(s): {', '.join(missing_global_disabled)}"
        )
    overlapping_global_presets = [
        name for name in default_global_disabled_presets if name in default_global_set
    ]
    if overlapping_global_presets:
        raise ValueError(
            "Preset(s) cannot be both default_global and default_global_disabled: "
            + ", ".join(overlapping_global_presets)
        )
    _validate_global_preset_apps("Default global preset", default_global_presets)
    _validate_global_preset_apps("Default global disabled preset", default_global_disabled_presets)
    missing_apps = [name for name in effective_default_apps if name not in apps]
    if missing_apps:
        raise ValueError(f"Missing default app(s): {', '.join(missing_apps)}")
    if default_harness and default_harness not in apps:
        raise ValueError(f"Missing default harness: {default_harness}")

    return {
        "schema": CATALOG_SCHEMA,
        "name": CATALOG_NAME,
        "generated_at": generated_at,
        "default_presets": list(default_presets),
        "default_global_presets": list(default_global_presets),
        "default_global_disabled_presets": list(default_global_disabled_presets),
        "default_apps": effective_default_apps,
        "required_apps": required_apps,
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
    default_global_presets: Sequence[str] = DEFAULT_GLOBAL_PRESETS,
    default_global_disabled_presets: Sequence[str] = DEFAULT_GLOBAL_DISABLED_PRESETS,
) -> Path:
    """Compile and write index.json with LF line endings."""
    index = compile_index(
        root,
        repo=repo,
        branch=branch,
        generated_at=generated_at,
        default_presets=default_presets,
        default_global_presets=default_global_presets,
        default_global_disabled_presets=default_global_disabled_presets,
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
    default_global_presets: Sequence[str] = DEFAULT_GLOBAL_PRESETS,
    default_global_disabled_presets: Sequence[str] = DEFAULT_GLOBAL_DISABLED_PRESETS,
) -> tuple[bool, str]:
    """Check whether index.json on disk matches the compiled output."""
    expected_text = render_index(
        compile_index(
            root,
            repo=repo,
            branch=branch,
            generated_at=generated_at,
            default_presets=default_presets,
            default_global_presets=default_global_presets,
            default_global_disabled_presets=default_global_disabled_presets,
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
