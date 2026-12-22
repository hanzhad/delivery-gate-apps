"""Tests for the pr-slicing skill app, diff-budget AGENTS.md rule, and pr-slicing preset."""

from __future__ import annotations

import hashlib
import json
import re
import sys
import unittest
from pathlib import Path
from typing import Any, Mapping

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT / "scripts") not in sys.path:
    sys.path.insert(0, str(REPO_ROOT / "scripts"))

import build_index  # noqa: E402

FORBIDDEN_SKILL_MANIFEST_KEYS = (
    "extends",
    "dependencies",
    "requires_apps",
    "command",
    "entrypoint",
    "default_hooks",
    "mcp_tools",
    "guard",
    "env_allowlist",
    "env_prefixes",
)


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _extract_frontmatter(markdown_text: str) -> str:
    match = re.match(r"^---\n(.*?)\n---\n", markdown_text, re.DOTALL)
    return match.group(1) if match else ""


class PrSlicingCatalogTests(unittest.TestCase):
    def test_pr_slicing_app_manifest_and_zero_code_contract(self) -> None:
        app_dir = REPO_ROOT / "apps" / "pr-slicing"
        self.assertTrue(app_dir.is_dir(), f"missing skill app directory: {app_dir}")

        manifest_path = app_dir / "app.json"
        self.assertTrue(manifest_path.is_file(), f"missing manifest: {manifest_path}")
        manifest_raw = manifest_path.read_bytes()
        self.assertNotIn(b"\r\n", manifest_raw, "apps/pr-slicing/app.json must use LF")
        manifest = json.loads(manifest_raw.decode("utf-8"))

        self.assertEqual(manifest.get("schema"), 1)
        self.assertEqual(manifest.get("name"), "pr-slicing")
        self.assertEqual(manifest.get("api_version"), 1)
        self.assertEqual(manifest.get("kind"), "skill")
        self.assertEqual(manifest.get("provides"), ["skill"])
        self.assertEqual(manifest.get("scopes"), ["global", "project"])
        self.assertEqual(manifest.get("artifacts"), {})
        self.assertTrue(isinstance(manifest.get("summary"), str) and manifest["summary"].strip())

        tags = manifest.get("tags")
        self.assertIsInstance(tags, list)
        self.assertTrue(tags)
        for tag in tags:
            self.assertIsInstance(tag, str)
            self.assertRegex(tag, build_index.TAG_RE)

        for forbidden_key in FORBIDDEN_SKILL_MANIFEST_KEYS:
            self.assertNotIn(
                forbidden_key,
                manifest,
                f"apps/pr-slicing/app.json must not declare {forbidden_key!r}",
            )

        agent = manifest.get("agent")
        self.assertIsInstance(agent, dict)
        self.assertTrue(isinstance(agent.get("when_to_use"), str) and agent["when_to_use"].strip())
        self.assertIsInstance(agent.get("prerequisites"), list)
        self.assertIsInstance(agent.get("options_schema"), dict)
        cfg_example = agent.get("config_example")
        self.assertIsInstance(cfg_example, dict)
        self.assertEqual(cfg_example.get("version"), 4)
        self.assertIn("pr-slicing", cfg_example.get("apps") or {})

        readme_path = app_dir / "README.md"
        self.assertTrue(readme_path.is_file(), f"missing README.md: {readme_path}")
        readme_raw = readme_path.read_bytes()
        self.assertNotIn(b"\r\n", readme_raw, "apps/pr-slicing/README.md must use LF")
        self.assertTrue(readme_raw.decode("utf-8").strip())

        for child in sorted(app_dir.iterdir()):
            self.assertFalse(child.is_symlink(), f"symlink forbidden: {child}")
            if child.is_dir():
                self.assertIn(child.name, build_index.SKILL_STATIC_DIRS, child)
                for nested in sorted(child.rglob("*")):
                    self.assertFalse(nested.is_symlink(), f"symlink forbidden: {nested}")
                    if nested.is_file():
                        self.assertEqual(nested.stat().st_mode & 0o111, 0, f"exec bit forbidden: {nested}")
                        self.assertNotIn(
                            nested.suffix.lower(),
                            build_index.FORBIDDEN_SKILL_EXTENSIONS,
                            f"forbidden extension: {nested}",
                        )
                        raw = nested.read_bytes()
                        self.assertNotIn(b"\r\n", raw, f"CRLF forbidden: {nested}")
                        for magic in build_index.FORBIDDEN_MAGIC_PREFIXES:
                            self.assertFalse(raw.startswith(magic), f"forbidden magic: {nested}")
            else:
                self.assertIn(child.name, build_index.SKILL_TOP_FILES, child)
                self.assertEqual(child.stat().st_mode & 0o111, 0, f"exec bit forbidden: {child}")
                self.assertNotIn(b"\r\n", child.read_bytes(), f"CRLF forbidden: {child}")

        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertIn("pr-slicing", index.get("apps") or {}, "pr-slicing missing from index.json")
        entry = index["apps"]["pr-slicing"]
        self.assertEqual(entry.get("kind"), "skill")
        self.assertEqual(entry.get("provides"), ["skill"])
        self.assertEqual(entry.get("artifacts"), {})
        self.assertEqual(entry.get("manifest_sha256"), _sha256(manifest_path))
        self.assertEqual(entry.get("files", {}).get("SKILL.md"), _sha256(app_dir / "SKILL.md"))
        self.assertEqual(entry.get("files", {}).get("AGENTS.md"), _sha256(app_dir / "AGENTS.md"))

    def test_pr_slicing_skill_md_frontmatter_and_core_concepts(self) -> None:
        skill_path = REPO_ROOT / "apps" / "pr-slicing" / "SKILL.md"
        self.assertTrue(skill_path.is_file(), f"missing SKILL.md: {skill_path}")
        raw = skill_path.read_bytes()
        self.assertNotIn(b"\r\n", raw, "apps/pr-slicing/SKILL.md must use LF")
        self.assertLessEqual(len(raw), 12000, "apps/pr-slicing/SKILL.md exceeds 12,000 byte budget")

        text = raw.decode("utf-8")
        frontmatter = _extract_frontmatter(text)
        self.assertTrue(frontmatter, "apps/pr-slicing/SKILL.md must start with YAML frontmatter")
        self.assertRegex(frontmatter, r"(?m)^name:\s*pr-slicing\s*$")
        self.assertRegex(frontmatter, r"(?m)^description:\s*\S+")

        self.assertRegex(
            text,
            r"(?i)\b(?:vertical(?:\s+slice)?|single[- ]domain|one[- ]domain)\b",
            "SKILL.md must cover vertical/single-domain slicing",
        )
        self.assertRegex(
            text,
            r"(?i)(?:shared|stateful).{0,80}primitive",
            "SKILL.md must cover landing shared stateful primitives",
        )
        self.assertRegex(
            text,
            r"(?i)consumer.{0,60}migrat",
            "SKILL.md must cover ordering shared primitives before consumer migrations",
        )
        self.assertRegex(
            text,
            r"(?i)\bparallel\b",
            "SKILL.md must cover parallel slices",
        )
        self.assertRegex(
            text,
            r"(?i)\bdisjoint\b",
            "SKILL.md must cover disjoint slices",
        )
        self.assertNotIn(
            "diff-budget",
            text,
            "apps/pr-slicing/SKILL.md must stay segregated and avoid mentioning sibling app diff-budget",
        )

    def test_pr_slicing_agents_md_matches_skill_app_hygiene(self) -> None:
        agents_path = REPO_ROOT / "apps" / "pr-slicing" / "AGENTS.md"
        self.assertTrue(agents_path.is_file(), f"missing AGENTS.md: {agents_path}")
        raw = agents_path.read_bytes()
        self.assertNotIn(b"\r\n", raw, "apps/pr-slicing/AGENTS.md must use LF")
        self.assertLessEqual(
            len(raw),
            build_index.MAX_AGENTS_MD_BYTES,
            "apps/pr-slicing/AGENTS.md exceeds 24 KiB cap",
        )
        text = raw.decode("utf-8")
        self.assertTrue(text.strip(), "apps/pr-slicing/AGENTS.md must be non-empty")
        self.assertNotIn("trigger: always_on", text)
        self.assertNotIn("alwaysApply:", text)
        self.assertNotIn(
            "diff-budget",
            text,
            "apps/pr-slicing/AGENTS.md must stay segregated and avoid mentioning sibling app diff-budget",
        )

    def test_diff_budget_agents_md_states_one_domain_per_pr_rule(self) -> None:
        agents_path = REPO_ROOT / "apps" / "diff-budget" / "AGENTS.md"
        self.assertTrue(agents_path.is_file(), f"missing diff-budget AGENTS.md: {agents_path}")
        raw = agents_path.read_bytes()
        self.assertNotIn(b"\r\n", raw, "apps/diff-budget/AGENTS.md must use LF")
        text = raw.decode("utf-8")
        self.assertTrue(text.strip())

        has_one_domain_per_pr = (
            re.search(
                r"(?i)\b(?:one|single)[\s-]+domain\b.{0,40}\b(?:per\s+)?(?:pr|pull\s+request)\b",
                text,
            )
            is not None
            or re.search(
                r"(?i)\b(?:pr|pull\s+request)\b.{0,40}\b(?:one|single)[\s-]+domain\b",
                text,
            )
            is not None
        )
        self.assertTrue(
            has_one_domain_per_pr,
            "apps/diff-budget/AGENTS.md must state the one-domain-per-PR rule",
        )
        self.assertRegex(
            text,
            r"(?i)`?diff-budget`?.{0,80}enforc|enforc.{0,80}`?diff-budget`?",
            "apps/diff-budget/AGENTS.md must note diff-budget enforcement",
        )
        self.assertNotIn(
            "pr-slicing",
            text,
            "apps/diff-budget/AGENTS.md must stay segregated and avoid mentioning sibling app pr-slicing",
        )

    def test_pr_slicing_preset_composes_pr_slicing_and_diff_budget_in_catalog(self) -> None:
        preset_dir = REPO_ROOT / "presets" / "pr-slicing"
        preset_path = preset_dir / "preset.json"
        readme_path = preset_dir / "README.md"
        self.assertTrue(preset_path.is_file(), f"missing preset.json: {preset_path}")
        self.assertTrue(readme_path.is_file(), f"missing README.md: {readme_path}")

        preset_raw = preset_path.read_bytes()
        self.assertNotIn(b"\r\n", preset_raw, "presets/pr-slicing/preset.json must use LF")
        readme_raw = readme_path.read_bytes()
        self.assertNotIn(b"\r\n", readme_raw, "presets/pr-slicing/README.md must use LF")
        self.assertTrue(readme_raw.decode("utf-8").strip())

        preset = json.loads(preset_raw.decode("utf-8"))
        self.assertEqual(preset.get("version"), 4)
        self.assertNotIn("pr_gate_required", preset)
        for legacy_key in build_index.LEGACY_V2_PRESET_KEYS:
            self.assertNotIn(legacy_key, preset)

        tags = preset.get("tags")
        self.assertIsInstance(tags, list)
        self.assertTrue(tags)
        for tag in tags:
            self.assertIsInstance(tag, str)
            self.assertRegex(tag, build_index.TAG_RE)

        apps_cfg = preset.get("apps")
        self.assertIsInstance(apps_cfg, Mapping)
        enabled_apps: set[str] = set()
        for inst_id, cfg in apps_cfg.items():
            if not isinstance(cfg, Mapping):
                continue
            if cfg.get("enabled", True) is False:
                continue
            enabled_apps.add(str(cfg.get("app") or inst_id))

        self.assertIn("pr-slicing", enabled_apps, "pr-slicing preset must compose pr-slicing")
        self.assertIn("diff-budget", enabled_apps, "pr-slicing preset must compose diff-budget")

        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertIn("pr-slicing", index.get("presets") or {}, "pr-slicing preset missing from index.json")
        meta = index["presets"]["pr-slicing"]
        self.assertEqual(meta.get("version"), 4)
        self.assertEqual(meta.get("sha256"), _sha256(preset_path))
        self.assertEqual(meta.get("readme"), "presets/pr-slicing/README.md")
        requires_apps = meta.get("requires_apps") or []
        self.assertIn("pr-slicing", requires_apps)
        self.assertIn("diff-budget", requires_apps)


if __name__ == "__main__":
    unittest.main()
