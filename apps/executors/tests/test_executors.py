"""Tests for the executors app."""

from __future__ import annotations

import io
import json
import sys
import unittest
from pathlib import Path
from typing import Any

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from executors_app import ExecutorsApp  # noqa: E402
from shared.dg_proto import ProtoError, serve_stdio  # noqa: E402


class ExecutorsAppTests(unittest.TestCase):
    def _run_frames(self, frames: list[dict[str, Any]]) -> list[dict[str, Any]]:
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(ExecutorsApp(), stdin=stdin, stdout=stdout), 0)
        return [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]

    def test_stdio_lifecycle_and_reviewer_evaluate(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "executors"}},
            {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
            {"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": {}},
            {"api_version": 1, "id": 4, "method": "reviewer.evaluate", "params": {"pr": {"body": "no block"}, "context": {"docs_only": True}}},
            {"api_version": 1, "id": 5, "method": "reviewer.evaluate", "params": {"pr": {"body": "<!-- EXECUTORS:START -->\n- dev\n<!-- EXECUTORS:END -->"}, "context": {}}},
            {"api_version": 1, "id": 6, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[0]["result"]["provides"], ["reviewer", "hooks"])
        self.assertTrue(resps[1]["result"]["executors"]["enabled"])
        self.assertEqual(resps[2]["result"], {"marker": None})
        self.assertEqual(resps[3]["result"]["status"], "FINDINGS")
        self.assertEqual(resps[4]["result"]["status"], "CLEAN")

    def test_action_validate_and_empty_block(self) -> None:
        app = ExecutorsApp()
        desc = app.action_describe({})
        self.assertTrue(desc["actions"]["validate"]["read_only"])
        self.assertFalse(desc["actions"]["validate"]["mutating"])

        with self.assertRaises(ProtoError) as ctx:
            app.action_run({"action": "unknown", "event": {}})
        self.assertEqual(ctx.exception.code, "UNKNOWN_ACTION")

        empty = app.action_run({
            "action": "validate",
            "event": {"pr": {"body": "<!-- EXECUTORS:START -->  \n<!-- EXECUTORS:END -->"}, "options": {"docs_only": True}},
        })
        self.assertEqual(empty["decision"], "tighten")
        self.assertEqual(empty["verdict"]["status"], "FIX_CONTRACT")
        self.assertEqual(empty["verdict"]["exit_code"], 3)

        valid = app.action_run({
            "action": "validate",
            "event": {"pr": {"body": "<!-- EXECUTORS:START -->\n- agent\n<!-- EXECUTORS:END -->"}},
        })
        self.assertEqual(valid["decision"], "continue")

    def test_version_and_manifest_migration(self) -> None:
        self.assertEqual(ExecutorsApp.version, "0.3.0")
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest.get("migration", {}).get("gate_keys"), ["executors"])

    def test_action_validate_fails_closed_when_pr_missing(self) -> None:
        app = ExecutorsApp()
        for event in ({}, {"pr": None}):
            res = app.action_run({"action": "validate", "event": event})
            self.assertEqual(res["decision"], "tighten")
            self.assertEqual(res["verdict"]["status"], "FIX_CONTRACT")
            self.assertEqual(res["verdict"]["exit_code"], 3)

    def test_rejects_comment_only_executors_block_and_accepts_agent_line(self) -> None:
        app = ExecutorsApp()
        for body in (
            "<!-- EXECUTORS:START -->\n<!-- comment -->\n<!-- EXECUTORS:END -->",
            "<!-- EXECUTORS:START -->\n# comment\n   \n<!-- EXECUTORS:END -->",
        ):
            eval_res = app.evaluate({"pr": {"body": body}, "context": {}})
            self.assertEqual(eval_res["status"], "FINDINGS", body)
            hook_res = app.action_run({"action": "validate", "event": {"pr": {"body": body}}})
            self.assertEqual(hook_res["decision"], "tighten", body)
            self.assertEqual(hook_res["verdict"]["status"], "FIX_CONTRACT", body)

        ok_body = "<!-- EXECUTORS:START -->\n<!-- hint -->\n- dev\n<!-- EXECUTORS:END -->"
        self.assertEqual(app.evaluate({"pr": {"body": ok_body}, "context": {}})["status"], "CLEAN")
        self.assertEqual(app.action_run({"action": "validate", "event": {"pr": {"body": ok_body}}})["decision"], "continue")


if __name__ == "__main__":
    unittest.main()
