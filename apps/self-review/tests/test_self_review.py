"""Tests for the self-review app."""

from __future__ import annotations

import io
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from self_review import SelfReviewApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class SelfReviewAppTests(unittest.TestCase):
    def _run_frames(self, frames: list[dict]) -> list[dict]:
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(SelfReviewApp(), stdin=stdin, stdout=stdout), 0)
        return [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]

    def test_diff_text_findings_and_tighten(self) -> None:
        diff = (
            "diff --git a/src/a.py b/src/a.py\n"
            "--- a/src/a.py\n"
            "+++ b/src/a.py\n"
            "@@ -1 +1,3 @@\n"
            "+breakpoint()\n"
            "+assert True\n"
            "diff --git a/src/b.py b/src/b.py\n"
            "--- a/src/b.py\n"
            "+++ b/src/b.py\n"
            "@@ -1 +1,2 @@\n"
            "+x = 1\n"
        )
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {}},
            {"api_version": 1, "id": 2, "method": "action.describe", "params": {}},
            {
                "api_version": 1,
                "id": 3,
                "method": "action.run",
                "params": {
                    "action": "run",
                    "event": {"options": {"require_clean": True, "max_files": 1}},
                    "diff_text": diff,
                },
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps))
        self.assertTrue(resps[1]["result"]["actions"]["run"]["read_only"])
        run_res = resps[2]["result"]
        self.assertEqual(run_res["decision"], "tighten")
        findings = run_res["verdict"]["details"]["self_review_findings"]
        self.assertEqual(len(findings), 3)
        self.assertIn("max_files=1", findings[0])
        self.assertIn("debug leftover", findings[1])
        self.assertIn("empty assertion", findings[2])

    def test_git_diff_fallback_when_diff_text_is_null(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            subprocess.run(["git", "-C", str(repo), "init", "-b", "main"], check=True, capture_output=True)
            subprocess.run(["git", "-C", str(repo), "config", "user.email", "test@example.com"], check=True, capture_output=True)
            subprocess.run(["git", "-C", str(repo), "config", "user.name", "Test"], check=True, capture_output=True)
            (repo / "app.js").write_text("const x = 1;\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(repo), "add", "app.js"], check=True, capture_output=True)
            subprocess.run(["git", "-C", str(repo), "commit", "-m", "init"], check=True, capture_output=True)
            (repo / "app.js").write_text("console.log('hi');\n", encoding="utf-8")

            resps = self._run_frames([
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"config": {"project_root": str(repo)}}},
                {
                    "api_version": 1,
                    "id": 2,
                    "method": "action.run",
                    "params": {
                        "action": "run",
                        "event": {"base_branch": "main", "options": {"require_clean": False}},
                        "diff_text": None,
                    },
                },
                {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
            ])
            self.assertTrue(resps[1]["ok"])
            self.assertEqual(resps[1]["result"]["decision"], "continue")
            self.assertIn("debug leftover", resps[1]["result"]["reason"])

    def test_version_default_require_clean_and_option_merging(self) -> None:
        self.assertEqual(SelfReviewApp.version, "0.3.0")
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertTrue(manifest["agent"]["options_schema"]["properties"]["require_clean"]["default"])

        diff = (
            "diff --git a/src/a.py b/src/a.py\n"
            "--- a/src/a.py\n+++ b/src/a.py\n@@ -1 +1,2 @@\n+breakpoint()\n"
            "diff --git a/src/b.py b/src/b.py\n"
            "--- a/src/b.py\n+++ b/src/b.py\n@@ -1 +1,2 @@\n+x = 1\n"
        )
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"config": {"options": {"max_files": 1}}}},
            {"api_version": 1, "id": 2, "method": "action.run", "params": {"action": "run", "event": {}, "diff_text": diff}},
            {"api_version": 1, "id": 3, "method": "action.run", "params": {"action": "run", "event": {"options": {"require_clean": False}}, "diff_text": diff}},
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps))
        tightened = resps[1]["result"]
        self.assertEqual(tightened["decision"], "tighten")
        self.assertEqual(tightened["verdict"]["status"], "FIX_FINDINGS")
        self.assertEqual(tightened["verdict"]["exit_code"], 3)
        self.assertEqual(len(tightened["verdict"]["details"]["self_review_findings"]), 2)
        continued = resps[2]["result"]
        self.assertEqual(continued["decision"], "continue")
        self.assertEqual(len(continued["findings"]), 2)

    def test_pr_changed_files_fallback_and_ignores_comments(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"config": {"project_root": "/nonexistent/repo"}}},
            {
                "api_version": 1,
                "id": 2,
                "method": "action.run",
                "params": {
                    "action": "run",
                    "diff_text": None,
                    "event": {
                        "pr": {
                            "changed_files": [
                                {"path": "src/app.js", "patch": "@@ -1 +1,2 @@\n+console.log('hi')\n"}
                            ]
                        }
                    },
                },
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "action.run",
                "params": {
                    "action": "run",
                    "diff_text": (
                        "diff --git a/src/c.py b/src/c.py\n"
                        "--- a/src/c.py\n+++ b/src/c.py\n@@ -1 +1,4 @@\n"
                        "+# console.log('ignored')\n"
                        "+# breakpoint()\n"
                        "+// debugger;\n"
                        "diff --git a/src/d.js b/src/d.js\n"
                        "--- a/src/d.js\n+++ b/src/d.js\n@@ -1 +1,2 @@\n"
                        "+/* console.debug('ignored') */\n"
                    ),
                    "event": {},
                },
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[1]["result"]["decision"], "tighten")
        self.assertEqual(resps[1]["result"]["verdict"]["status"], "FIX_FINDINGS")
        self.assertEqual(resps[2]["result"]["decision"], "continue")
        self.assertEqual(resps[2]["result"]["findings"], [])


if __name__ == "__main__":
    unittest.main()
