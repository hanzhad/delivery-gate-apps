"""Contract tests for human-readable public READMEs and non-engine category tags."""

from __future__ import annotations

import json
import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
TAG_RE = re.compile(r"^[a-z0-9]+(?:-[a-z0-9]+)*$")
ENGINE_PROVIDES_TAGS = frozenset(
    {"reviewer", "hooks", "guard", "workspace", "forge", "tracker", "harness", "skill"}
)
FORBIDDEN_README_PHRASES = (
    "python3 apps/",
    "WorkspacePort",
    "ForgePort",
    "TrackerPort",
    "ReviewerPort",
    "NDJSON frames",
    "reverse-RPC",
    "api_version: 1",
)


class PublicDocsAndTagsTests(unittest.TestCase):
    def _assert_human_tags(self, tags: object, source: Path) -> None:
        self.assertIsInstance(tags, list, f"{source}: tags must be a list")
        self.assertTrue(tags, f"{source}: tags must not be empty")
        seen: set[str] = set()
        for tag in tags:
            self.assertIsInstance(tag, str, f"{source}: tag must be a string")
            self.assertRegex(tag, TAG_RE, f"{source}: tag {tag!r} must be lowercase kebab-case")
            self.assertNotIn(
                tag,
                ENGINE_PROVIDES_TAGS,
                f"{source}: tag {tag!r} must not duplicate an engine provides value",
            )
            self.assertNotIn(tag, seen, f"{source}: duplicate tag {tag!r}")
            seen.add(tag)

    def _assert_human_readme(self, readme_path: Path, expected_name: str) -> None:
        self.assertTrue(readme_path.is_file(), f"missing README.md: {readme_path}")
        raw = readme_path.read_bytes()
        self.assertNotIn(b"\r\n", raw, f"{readme_path} must use LF line endings")
        text = raw.decode("utf-8").strip()
        self.assertTrue(text, f"{readme_path} must not be empty")
        first_line = text.splitlines()[0].strip()
        self.assertEqual(
            first_line,
            f"# {expected_name}",
            f"{readme_path} must start with '# {expected_name}'",
        )
        for phrase in FORBIDDEN_README_PHRASES:
            self.assertNotIn(
                phrase,
                text,
                f"{readme_path} must not contain agent/protocol jargon {phrase!r}",
            )

    def test_app_tags_use_human_categories_without_engine_provides(self) -> None:
        manifests = sorted((REPO_ROOT / "apps").glob("*/app.json"))
        self.assertTrue(manifests)
        for manifest_path in manifests:
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
            self._assert_human_tags(manifest.get("tags"), manifest_path)

    def test_preset_tags_use_human_categories_without_engine_provides(self) -> None:
        presets = sorted((REPO_ROOT / "presets").glob("*/preset.json"))
        self.assertTrue(presets)
        for preset_path in presets:
            preset = json.loads(preset_path.read_text(encoding="utf-8"))
            self._assert_human_tags(preset.get("tags"), preset_path)

    def test_app_and_preset_readmes_are_human_readable(self) -> None:
        app_readmes = sorted((REPO_ROOT / "apps").glob("*/README.md"))
        preset_readmes = sorted((REPO_ROOT / "presets").glob("*/README.md"))
        self.assertTrue(app_readmes)
        self.assertTrue(preset_readmes)
        for readme_path in [*app_readmes, *preset_readmes]:
            self._assert_human_readme(readme_path, readme_path.parent.name)

    def test_index_tags_match_human_category_rules(self) -> None:
        index_path = REPO_ROOT / "index.json"
        index = json.loads(index_path.read_text(encoding="utf-8"))
        for name, entry in sorted(index.get("apps", {}).items()):
            self._assert_human_tags(entry.get("tags"), index_path / "apps" / name)
        for name, entry in sorted(index.get("presets", {}).items()):
            self._assert_human_tags(entry.get("tags"), index_path / "presets" / name)


if __name__ == "__main__":
    unittest.main()
