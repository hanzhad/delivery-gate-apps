"""Tests for the starter app."""

from __future__ import annotations

import io
import json
import sys
import unittest
from pathlib import Path

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from shared.dg_proto import serve_stdio  # noqa: E402
from starter import StarterApp  # noqa: E402


class StarterAppTests(unittest.TestCase):
    def _run_frames(self, frames: list[dict]) -> list[dict]:
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        code = serve_stdio(StarterApp(), stdin=stdin, stdout=stdout)
        self.assertEqual(code, 0)
        return [json.loads(line) for line in stdout.getvalue().splitlines() if line.strip()]

    def test_stdio_lifecycle_and_echo(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "starter"}},
            {"api_version": 1, "id": 2, "method": "action.describe", "params": {}},
            {
                "api_version": 1,
                "id": 3,
                "method": "action.run",
                "params": {
                    "action": "echo",
                    "event": {"stage": "gate_evaluate", "when": "before", "repo": "acme/demo"},
                    "diff_text": None,
                },
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertEqual(len(resps), 4)
        self.assertTrue(all(r["ok"] for r in resps))
        self.assertEqual(resps[0]["result"]["name"], "starter")
        self.assertEqual(resps[0]["result"]["provides"], ["hooks"])
        self.assertIn("echo", resps[1]["result"]["actions"])
        self.assertEqual(resps[2]["result"]["decision"], "continue")
        self.assertEqual(resps[2]["result"]["echo"]["repo"], "acme/demo")

    def test_check_detects_forbidden_substring_and_tightens(self) -> None:
        diff = "--- a/app.py\n+++ b/app.py\n@@ -1 +1,2 @@\n+x = 'DO_NOT_COMMIT'\n"
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {}},
            {
                "api_version": 1,
                "id": 2,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "event": {
                        "stage": "gate_evaluate",
                        "when": "before",
                        "options": {
                            "forbidden_substrings": ["DO_NOT_COMMIT"],
                            "require_clean": True,
                        },
                    },
                    "diff_text": diff,
                },
            },
            {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(resps[1]["ok"])
        self.assertEqual(resps[1]["result"]["decision"], "tighten")
        self.assertEqual(resps[1]["result"]["verdict"]["status"], "FIX_FINDINGS")
        self.assertEqual(resps[1]["result"]["verdict"]["exit_code"], 3)

    def test_version_and_merges_default_event_and_params_options(self) -> None:
        self.assertEqual(StarterApp.version, "0.3.0")
        resps = self._run_frames([
            {
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {"config": {"options": {"forbidden_substrings": ["SECRET_A"], "require_clean": True}}},
            },
            {
                "api_version": 1,
                "id": 2,
                "method": "action.run",
                "params": {
                    "action": "echo",
                    "event": {"stage": "gate_evaluate", "when": "before", "options": {"extra": "ev"}},
                    "options": {"require_clean": False},
                },
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "event": {"options": {"forbidden_substrings": ["SECRET_B"]}},
                    "options": {"forbidden_substrings": ["SECRET_C"]},
                    "diff_text": "+x = 'SECRET_C'\n",
                },
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[0]["result"]["version"], "0.3.0")
        self.assertEqual(
            resps[1]["result"]["echo"]["options"],
            {"forbidden_substrings": ["SECRET_A"], "extra": "ev", "require_clean": False},
        )
        self.assertEqual(resps[2]["result"]["decision"], "tighten")
        self.assertEqual(resps[2]["result"]["verdict"]["status"], "FIX_FINDINGS")

    def test_check_falls_back_to_pr_changed_files_when_diff_text_none(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {}},
            {
                "api_version": 1,
                "id": 2,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "diff_text": None,
                    "event": {
                        "pr": {
                            "changed_files": [
                                {"path": "src/app.py", "patch": "@@ -1 +1,2 @@\n+x = 'DO_NOT_COMMIT'\n"}
                            ]
                        },
                        "options": {"forbidden_substrings": ["DO_NOT_COMMIT"], "require_clean": True},
                    },
                },
            },
            {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[1]["result"]["decision"], "tighten")
        self.assertEqual(resps[1]["result"]["verdict"]["status"], "FIX_FINDINGS")
        self.assertEqual(resps[1]["result"]["verdict"]["exit_code"], 3)


if __name__ == "__main__":
    unittest.main()
