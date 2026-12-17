"""Tests for the cursor harness app."""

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

import cursor_app  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class CursorTests(unittest.TestCase):
    def test_manifest_isolation_and_protected_paths(self) -> None:
        mf = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(mf["name"], "cursor")
        self.assertEqual(mf["provides"], ["harness"])
        for forbidden in ("extends", "dependencies", "requires_apps"):
            self.assertNotIn(forbidden, mf)
        self.assertEqual(mf["guard"]["protected_paths"], [".cursor/rules/dg-*.mdc"])

    def test_harness_install_check_uninstall_preserves_user_config(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / "cursor-home"
            target.mkdir()
            (target / "mcp.json").write_text(json.dumps({"mcpServers": {"other": {"command": "other-mcp"}}}), encoding="utf-8")
            (target / "hooks.json").write_text(json.dumps({"version": 1, "hooks": {"preToolUse": [{"command": "user-hook"}]}}), encoding="utf-8")

            app = cursor_app.CursorApp()
            frames = [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "cursor"}},
                {"api_version": 1, "id": 2, "method": "harness.install", "params": {"target_dir": str(target), "delivery_gate_bin": "/opt/dg/bin/delivery-gate", "os_name": "linux"}},
                {"api_version": 1, "id": 3, "method": "harness.check", "params": {"target_dir": str(target), "delivery_gate_bin": "/opt/dg/bin/delivery-gate", "os_name": "linux"}},
            ]
            stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
            stdout = io.StringIO()
            self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
            resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
            self.assertTrue(all(r["ok"] for r in resps), resps)
            self.assertTrue(resps[2]["result"]["ok"])

            mcp = json.loads((target / "mcp.json").read_text(encoding="utf-8"))
            self.assertIn("other", mcp["mcpServers"])
            self.assertEqual(mcp["mcpServers"]["delivery-gate-rw"]["args"], ["mcp", "--mode", "rw"])

            hooks = json.loads((target / "hooks.json").read_text(encoding="utf-8"))
            self.assertEqual(len(hooks["hooks"]["preToolUse"]), 2)
            self.assertEqual(len(hooks["hooks"]["stop"]), 1)

            # Drift detection
            (target / "mcp.json").write_text(json.dumps({"mcpServers": {"other": {"command": "other-mcp"}}}), encoding="utf-8")
            chk = app.harness_check({"target_dir": str(target), "delivery_gate_bin": "/opt/dg/bin/delivery-gate", "os_name": "linux"})
            self.assertFalse(chk["ok"])
            self.assertIn("mcp.json", chk["drifted"])

            # Uninstall preserves user entries and removes only delivery-gate entries
            un = app.harness_uninstall({"target_dir": str(target)})
            self.assertTrue(un["ok"])
            mcp_after = json.loads((target / "mcp.json").read_text(encoding="utf-8"))
            self.assertEqual(mcp_after["mcpServers"], {"other": {"command": "other-mcp"}})
            hooks_after = json.loads((target / "hooks.json").read_text(encoding="utf-8"))
            self.assertEqual(hooks_after["hooks"]["preToolUse"], [{"command": "user-hook"}])
            self.assertNotIn("stop", hooks_after["hooks"])

    def test_harness_sync_rules_mdc_markers_prune_and_symlink_safety(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            rules_dir = repo / ".cursor" / "rules"
            rules_dir.mkdir(parents=True)
            (rules_dir / "user.mdc").write_text("# User rule\n", encoding="utf-8")
            (rules_dir / "dg-custom.mdc").write_text("# Unmanaged\n", encoding="utf-8")

            app = cursor_app.CursorApp()
            res = app.harness_sync_rules({
                "project_root": str(repo),
                "apps": [
                    {"app": "one", "agents_md": "# One\n\nRule one."},
                    {"app": "two", "agents_md": "# Two\n\nRule two."},
                ],
            })
            self.assertTrue(res["ok"])
            one_mdc = (rules_dir / "dg-one.mdc").read_text(encoding="utf-8")
            self.assertTrue(one_mdc.startswith("---\nalwaysApply: true\n---\n"))
            self.assertIn("<!-- delivery-gate:managed app=one -->", one_mdc)

            # Unmanaged dg-*.mdc cannot be overwritten
            with self.assertRaises(PermissionError):
                app.harness_sync_rules({"project_root": str(repo), "apps": [{"app": "custom", "agents_md": "# X"}]})

            # Pruning removes only managed stale .mdc files
            res2 = app.harness_sync_rules({"project_root": str(repo), "apps": [{"app": "two", "agents_md": "# Two"}]})
            self.assertFalse((rules_dir / "dg-one.mdc").exists())
            self.assertTrue((rules_dir / "dg-two.mdc").is_file())
            self.assertTrue((rules_dir / "user.mdc").is_file())
            self.assertTrue((rules_dir / "dg-custom.mdc").is_file())
            self.assertIn(".cursor/rules/dg-one.mdc", res2["removed"])
            self.assertIn(".cursor/rules/dg-one.mdc", res2["pruned"])

            # Symlink target is refused
            sym = rules_dir / "dg-link.mdc"
            try:
                sym.symlink_to(rules_dir / "user.mdc")
            except OSError:
                pass
            else:
                with self.assertRaises(PermissionError):
                    app.harness_sync_rules({"project_root": str(repo), "apps": [{"app": "link", "agents_md": "# Link"}]})


if __name__ == "__main__":
    unittest.main()
