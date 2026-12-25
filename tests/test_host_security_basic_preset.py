"""Contract tests for APPS-3: host-security-basic preset and build_index cleanup."""

from __future__ import annotations

import json
import sys
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT / "scripts") not in sys.path:
    sys.path.insert(0, str(REPO_ROOT / "scripts"))

import build_index  # noqa: E402


class HostSecurityBasicPresetTests(unittest.TestCase):
    def test_preset_includes_shell_harness(self) -> None:
        preset_path = REPO_ROOT / "presets" / "host-security-basic" / "preset.json"
        preset = json.loads(preset_path.read_text(encoding="utf-8"))
        apps = preset.get("apps")
        self.assertIsInstance(apps, dict)
        self.assertIn("shell-harness", apps)
        self.assertEqual(apps["shell-harness"], {})

    def test_index_lists_shell_harness_in_requires_apps(self) -> None:
        index_path = REPO_ROOT / "index.json"
        index = json.loads(index_path.read_text(encoding="utf-8"))
        preset_meta = index["presets"]["host-security-basic"]
        self.assertIn("shell-harness", preset_meta["requires_apps"])

    def test_build_index_omits_default_global_disabled(self) -> None:
        script_path = REPO_ROOT / "scripts" / "build_index.py"
        script_text = script_path.read_text(encoding="utf-8")
        self.assertNotIn("default_global_disabled", script_text.lower())

        compiled = build_index.compile_index(REPO_ROOT)
        self.assertNotIn("default_global_disabled_presets", compiled)
        for preset_name, preset_meta in compiled["presets"].items():
            self.assertNotIn("default_global_disabled", preset_meta, preset_name)

    def test_index_json_omits_default_global_disabled(self) -> None:
        index_path = REPO_ROOT / "index.json"
        index_text = index_path.read_text(encoding="utf-8")
        self.assertNotIn("default_global_disabled", index_text.lower())


if __name__ == "__main__":
    unittest.main()
