"""Tests for the static GitHub Pages marketplace UI."""

from __future__ import annotations

import json
import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
INDEX_HTML = REPO_ROOT / "index.html"
NOJEKYLL = REPO_ROOT / ".nojekyll"
INDEX_JSON = REPO_ROOT / "index.json"

EXTERNAL_ASSET_RE = re.compile(
    r"""(?:<(?:script|link)\b[^>]+(?:src|href)|@import\s+(?:url\()?)\s*=?\s*["']?(?:https?:|//)""",
    re.IGNORECASE,
)


class PagesMarketplaceUiTests(unittest.TestCase):
    def test_required_root_files_exist(self) -> None:
        self.assertTrue(INDEX_HTML.is_file(), "index.html must exist at repo root")
        self.assertTrue(NOJEKYLL.is_file(), ".nojekyll must exist at repo root")

    def test_index_html_uses_lf_and_stays_within_size_budget(self) -> None:
        raw = INDEX_HTML.read_bytes()
        self.assertNotIn(b"\r\n", raw, "index.html must use LF line endings")
        line_count = len(raw.splitlines())
        self.assertLessEqual(line_count, 600, f"index.html has {line_count} lines (> 600)")
        self.assertLessEqual(len(raw), 24576, f"index.html is {len(raw)} bytes (> 24576)")

    def test_no_external_cdn_assets(self) -> None:
        html = INDEX_HTML.read_text(encoding="utf-8")
        matches = EXTERNAL_ASSET_RE.findall(html)
        self.assertEqual(matches, [], f"External CDN assets are forbidden: {matches}")

    def test_loads_local_index_and_required_controls(self) -> None:
        html = INDEX_HTML.read_text(encoding="utf-8")
        self.assertIn("./index.json", html)
        for category in (
            "all",
            "workspace",
            "forge",
            "tracker",
            "reviewer",
            "hooks",
            "harness",
            "preset",
        ):
            self.assertIn(f'"{category}"', html)
        self.assertIn("delivery-gate app install ", html)
        self.assertIn("delivery-gate init --preset official/", html)
        self.assertIn("prerequisites", html)
        self.assertIn("requires_apps", html)
        self.assertIn("apps/", html)
        self.assertIn("presets/", html)
        self.assertIn("/README.md", html)

    def test_includes_xss_html_escaping(self) -> None:
        html = INDEX_HTML.read_text(encoding="utf-8")
        self.assertIn("function escapeHtml", html)
        for entity in ("&amp;", "&lt;", "&gt;", "&quot;"):
            self.assertIn(entity, html)
        self.assertIn("function safeHref", html)

    def test_safe_href_does_not_double_escape_markdown_urls(self) -> None:
        html = INDEX_HTML.read_text(encoding="utf-8")
        match = re.search(r"function safeHref\([^)]*\)\s*\{([^}]*)\}", html)
        self.assertIsNotNone(match, "safeHref function must be defined")
        body = match.group(1)
        self.assertIn("escapeHtml", html)
        self.assertNotIn("escapeHtml(", body, "safeHref must not double-escape pre-escaped URLs")
        self.assertIn("""!/["'<>]/""", body)

    def test_all_catalog_readme_paths_exist(self) -> None:
        catalog = json.loads(INDEX_JSON.read_text(encoding="utf-8"))
        for name, entry in catalog.get("apps", {}).items():
            readme = entry.get("readme") or f"apps/{name}/README.md"
            self.assertTrue((REPO_ROOT / readme).is_file(), f"missing {readme}")
        for name, entry in catalog.get("presets", {}).items():
            readme = entry.get("readme") or f"presets/{name}/README.md"
            self.assertTrue((REPO_ROOT / readme).is_file(), f"missing {readme}")


if __name__ == "__main__":
    unittest.main()
