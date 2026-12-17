"""Tests for the claude-code harness app."""

from __future__ import annotations

import io
import json
import sys
import tempfile
import unittest
from pathlib import Path

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

import claude_code_app  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class ClaudeCodeTests(unittest.TestCase):
    def test_manifest_isolation_and_protected_paths(self) -> None:
        mf = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(mf["name"], "claude-code")
        self.assertEqual(mf["provides"], ["harness"])
        for forbidden in ("extends", "dependencies", "requires_apps"):
            self.assertNotIn(forbidden, mf)
        self.assertEqual(mf["guard"]["protected_paths"], [".claude/rules/dg-*.md", ".claude/skills/dg-*/**"])

    def test_harness_install_check_uninstall_preserves_user_settings(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / "claude-home"
            target.mkdir()
            (target / "settings.json").write_text(
                json.dumps({"theme": "dark", "hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "echo user"}]}]}}),
                encoding="utf-8",
            )
            app = claude_code_app.ClaudeCodeApp()
            frames = [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "claude-code"}},
                {"api_version": 1, "id": 2, "method": "harness.install", "params": {"target_dir": str(target), "delivery_gate_bin": "/opt/dg/bin/delivery-gate", "os_name": "linux"}},
                {"api_version": 1, "id": 3, "method": "harness.check", "params": {"target_dir": str(target), "delivery_gate_bin": "/opt/dg/bin/delivery-gate", "os_name": "linux"}},
            ]
            stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
            stdout = io.StringIO()
            self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
            resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
            self.assertTrue(all(r["ok"] for r in resps), resps)
            self.assertTrue(resps[2]["result"]["ok"])

            st = json.loads((target / "settings.json").read_text(encoding="utf-8"))
            self.assertEqual(st["theme"], "dark")
            self.assertEqual(len(st["hooks"]["PreToolUse"]), 2)
            self.assertEqual(len(st["hooks"]["Stop"]), 1)

            mcp = json.loads((target / "plugins" / "delivery-gate" / ".mcp.json").read_text(encoding="utf-8"))
            self.assertEqual(mcp["mcpServers"]["delivery-gate-ro"]["args"], ["mcp", "--mode", "ro"])

            # Drift detection
            (target / "plugins" / "delivery-gate" / ".mcp.json").write_text("{}", encoding="utf-8")
            chk = app.harness_check({"target_dir": str(target), "delivery_gate_bin": "/opt/dg/bin/delivery-gate", "os_name": "linux"})
            self.assertFalse(chk["ok"])
            self.assertIn("plugins/delivery-gate/.mcp.json", chk["drifted"])

            # Uninstall preserves user settings and removes only dg hooks + plugin
            un = app.harness_uninstall({"target_dir": str(target)})
            self.assertTrue(un["ok"])
            self.assertFalse((target / "plugins" / "delivery-gate").exists())
            st_after = json.loads((target / "settings.json").read_text(encoding="utf-8"))
            self.assertEqual(st_after["theme"], "dark")
            self.assertEqual(len(st_after["hooks"]["PreToolUse"]), 1)
            self.assertNotIn("Stop", st_after["hooks"])

    def test_harness_sync_rules_markers_prune_and_symlink_safety(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            rules_dir = repo / ".claude" / "rules"
            skills_dir = repo / ".claude" / "skills"
            rules_dir.mkdir(parents=True)
            (rules_dir / "user.md").write_text("# User rule\n", encoding="utf-8")
            (rules_dir / "dg-custom.md").write_text("# Unmanaged\n", encoding="utf-8")

            app = claude_code_app.ClaudeCodeApp()
            res = app.harness_sync_rules({
                "project_root": str(repo),
                "apps": [
                    {"app": "one", "agents_md": "# One\n\nRule one.", "skill_md": "---\nname: one\n---\n\nDo one."},
                    {"app": "two", "agents_md": "# Two\n\nRule two."},
                ],
            })
            self.assertTrue(res["ok"])
            one_rule = (rules_dir / "dg-one.md").read_text(encoding="utf-8")
            self.assertIn("<!-- delivery-gate:managed app=one -->", one_rule)
            one_skill = (skills_dir / "dg-one" / "SKILL.md").read_text(encoding="utf-8")
            self.assertTrue(one_skill.startswith("---\nname: one\n---"))
            self.assertIn("<!-- delivery-gate:managed app=one -->", one_skill)

            # Unmanaged dg-* cannot be overwritten
            with self.assertRaises(PermissionError):
                app.harness_sync_rules({"project_root": str(repo), "apps": [{"app": "custom", "agents_md": "# X"}]})

            # Pruning removes only managed stale files
            res2 = app.harness_sync_rules({"project_root": str(repo), "apps": [{"app": "two", "agents_md": "# Two"}]})
            self.assertFalse((rules_dir / "dg-one.md").exists())
            self.assertFalse((skills_dir / "dg-one").exists())
            self.assertTrue((rules_dir / "dg-two.md").is_file())
            self.assertTrue((rules_dir / "user.md").is_file())
            self.assertTrue((rules_dir / "dg-custom.md").is_file())
            self.assertIn(".claude/rules/dg-one.md", res2["removed"])
            self.assertIn(".claude/rules/dg-one.md", res2["pruned"])

            # Symlink target is refused
            sym = rules_dir / "dg-link.md"
            try:
                sym.symlink_to(rules_dir / "user.md")
            except OSError:
                pass
            else:
                with self.assertRaises(PermissionError):
                    app.harness_sync_rules({"project_root": str(repo), "apps": [{"app": "link", "agents_md": "# Link"}]})

    def test_manifest_guard_mappings_and_version(self) -> None:
        self.assertEqual(claude_code_app.ClaudeCodeApp.version, "0.3.0")
        mf = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertRegex(mf["version"], r"^\d+\.\d+\.\d+")

        gd = mf["guard"]
        pm = gd.get("payload_mapping")
        self.assertIsInstance(pm, dict)
        self.assertTrue(pm)

        def _keys(mapping: dict, base: str) -> list[str]:
            val = mapping.get(f"{base}_keys") or mapping.get(f"{base}_key") or mapping.get(base)
            if isinstance(val, str):
                return [val]
            return list(val) if isinstance(val, list) else []

        self.assertIn("session_id", _keys(pm, "session_id"))
        self.assertIn("tool_name", _keys(pm, "tool_name"))
        self.assertIn("tool_input", _keys(pm, "tool_args") or _keys(pm, "args"))
        self.assertIn("command", _keys(pm, "command"))
        self.assertIn("file_path", _keys(pm, "path"))

        rm = gd.get("response_mapping")
        self.assertIsInstance(rm, dict)
        self.assertTrue(isinstance(rm.get("check") or rm.get("pre_tool"), dict) and (rm.get("check") or rm.get("pre_tool")))
        self.assertTrue(isinstance(rm.get("stop"), dict) and rm.get("stop"))

        self.assertTrue(
            {"Bash", "Write", "Edit", "MultiEdit", "NotebookEdit"}.issubset(
                set(gd.get("mutating_tools") or [])
            )
        )
        self.assertTrue(
            {"Write", "Edit", "MultiEdit", "NotebookEdit"}.issubset(
                set(gd.get("coordinator_blocked_tools") or [])
            )
        )
        self.assertEqual(gd.get("exec_tools"), ["Bash"])

    def test_harness_install_hooks_canonical_settings_only(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / "claude-home"
            app = claude_code_app.ClaudeCodeApp()
            frames = [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "claude-code"}},
                {"api_version": 1, "id": 2, "method": "harness.install", "params": {"target_dir": str(target), "delivery_gate_bin": "/opt/dg/bin/delivery-gate", "os_name": "linux"}},
                {"api_version": 1, "id": 3, "method": "harness.check", "params": {"target_dir": str(target), "delivery_gate_bin": "/opt/dg/bin/delivery-gate", "os_name": "linux"}},
            ]
            stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
            stdout = io.StringIO()
            self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
            resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
            self.assertTrue(all(r["ok"] for r in resps), resps)
            self.assertEqual(resps[0]["result"]["version"], "0.3.0")
            self.assertNotIn("plugins/delivery-gate/hooks/hooks.json", resps[1]["result"]["files"])
            self.assertFalse((target / "plugins" / "delivery-gate" / "hooks" / "hooks.json").exists())
            self.assertTrue(resps[2]["result"]["ok"])

            st = json.loads((target / "settings.json").read_text(encoding="utf-8"))
            self.assertTrue(st["hooks"]["PreToolUse"])
            self.assertTrue(st["hooks"]["Stop"])


if __name__ == "__main__":
    unittest.main()
