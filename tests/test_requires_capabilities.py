"""Unit tests for requires_capabilities validation in scripts/build_index.py."""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
if str(REPO_ROOT / "scripts") not in sys.path:
    sys.path.insert(0, str(REPO_ROOT / "scripts"))

import build_index  # noqa: E402


def _write_skill_app(
    root: Path,
    name: str,
    manifest_extra: dict[str, object] | None = None,
) -> None:
    app_dir = root / "apps" / name
    app_dir.mkdir(parents=True, exist_ok=True)
    manifest: dict[str, object] = {
        "schema": 1,
        "name": name,
        "version": "1.0.0",
        "kind": "skill",
        "provides": ["skill"],
        "api_version": 1,
        "scopes": ["global", "project"],
        "summary": "Test skill app.",
        "tags": ["skill", name],
        "license": "MIT",
        "artifacts": {},
        "agent": {
            "when_to_use": "Use in contract tests.",
            "prerequisites": [],
            "options_schema": {"type": "object", "properties": {}, "additionalProperties": False},
            "config_example": {"version": 4, "apps": {name: {}}},
        },
    }
    if manifest_extra:
        manifest.update(manifest_extra)
    (app_dir / "app.json").write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    (app_dir / "SKILL.md").write_text(
        f"---\nname: {name}\ndescription: Test skill\n---\n\n# {name}\n",
        encoding="utf-8",
    )
    (app_dir / "README.md").write_text(f"# {name}\n\nTest skill app.\n", encoding="utf-8")


def _write_executable_app(
    root: Path,
    name: str,
    manifest_extra: dict[str, object] | None = None,
) -> None:
    app_dir = root / "apps" / name
    app_dir.mkdir(parents=True, exist_ok=True)
    manifest: dict[str, object] = {
        "schema": 1,
        "name": name,
        "version": "1.0.0",
        "kind": "hooks",
        "provides": ["hooks"],
        "api_version": 1,
        "summary": "Test executable hook app.",
        "tags": ["hooks", name],
        "license": "MIT",
        "env_allowlist": [],
        "env_prefixes": [],
        "artifacts": {
            "linux-amd64": {
                "url": f"https://github.com/hanzhad/delivery-gate-apps/releases/download/v1.0.0/{name}-1.0.0-linux-amd64.tar.gz",
                "sha256": "0" * 64,
                "entrypoint": name,
            },
        },
        "agent": {
            "when_to_use": "Use in contract tests.",
            "prerequisites": [],
            "options_schema": {"type": "object", "properties": {}, "additionalProperties": False},
            "config_example": {"version": 4, "apps": {name: {}}},
        },
    }
    if manifest_extra:
        manifest.update(manifest_extra)
    (app_dir / "app.json").write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    (app_dir / "README.md").write_text(f"# {name}\n\nTest executable hook app.\n", encoding="utf-8")


class TestBuildIndexRequiresCapabilities(unittest.TestCase):
    """Verify requires_capabilities and capabilities rules in build_index.py."""

    def test_pure_skill_requires_capabilities_propagates_to_index(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "presets").mkdir()
            _write_skill_app(
                root,
                "session-skill",
                {"requires_capabilities": ["session_transcript", "session_spawn"]},
            )
            index = build_index.compile_index(
                root,
                default_presets=(),
                default_global_presets=(),
                default_global_disabled_presets=(),
                default_apps=(),
                default_harness="",
            )
            entry = index["apps"]["session-skill"]
            self.assertEqual(
                entry.get("requires_capabilities"),
                ["session_transcript", "session_spawn"],
            )

    def test_requires_capabilities_rejects_invalid_identifier(self) -> None:
        for bad in (["Bad-Cap"], ["1leading_digit"], [""], ["UPPER"]):
            with self.subTest(bad=bad), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                (root / "presets").mkdir()
                _write_skill_app(root, "bad-skill", {"requires_capabilities": bad})
                with self.assertRaisesRegex(ValueError, "requires_capabilities"):
                    build_index.compile_index(
                        root,
                        default_presets=(),
                        default_global_presets=(),
                        default_global_disabled_presets=(),
                        default_apps=(),
                        default_harness="",
                    )

    def test_requires_capabilities_rejects_duplicates(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "presets").mkdir()
            _write_skill_app(
                root,
                "dup-skill",
                {"requires_capabilities": ["session_spawn", "session_spawn"]},
            )
            with self.assertRaisesRegex(ValueError, "requires_capabilities"):
                build_index.compile_index(
                    root,
                    default_presets=(),
                    default_global_presets=(),
                    default_global_disabled_presets=(),
                    default_apps=(),
                    default_harness="",
                )

    def test_requires_capabilities_rejected_on_non_skill_app(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "presets").mkdir()
            _write_executable_app(
                root,
                "exec-hook",
                {"requires_capabilities": ["session_spawn"]},
            )
            with self.assertRaisesRegex(ValueError, "requires_capabilities"):
                build_index.compile_index(
                    root,
                    default_presets=(),
                    default_global_presets=(),
                    default_global_disabled_presets=(),
                    default_apps=(),
                    default_harness="",
                )

    def test_capabilities_rejected_on_pure_skill_app(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "presets").mkdir()
            _write_skill_app(
                root,
                "cap-skill",
                {"capabilities": ["session_spawn"]},
            )
            with self.assertRaisesRegex(ValueError, "capabilities"):
                build_index.compile_index(
                    root,
                    default_presets=(),
                    default_global_presets=(),
                    default_global_disabled_presets=(),
                    default_apps=(),
                    default_harness="",
                )


if __name__ == "__main__":
    unittest.main()