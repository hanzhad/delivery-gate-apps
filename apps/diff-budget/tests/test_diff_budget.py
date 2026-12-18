"""Tests for the diff-budget app."""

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

from diff_budget_app import DiffBudgetApp, parse_unified_diff  # noqa: E402
from shared.dg_proto import ProtoError, serve_stdio  # noqa: E402


class DiffBudgetAppTests(unittest.TestCase):
    def _run_frames(self, frames: list[dict[str, Any]]) -> list[dict[str, Any]]:
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(DiffBudgetApp(), stdin=stdin, stdout=stdout), 0)
        return [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]

    def test_initialize_health_and_bypass_marker(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "diff-budget"}},
            {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
            {"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": {}},
            {"api_version": 1, "id": 4, "method": "action.describe", "params": {}},
            {"api_version": 1, "id": 5, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[0]["result"]["provides"], ["reviewer", "hooks"])
        self.assertEqual(resps[0]["result"]["priority"], 10)
        self.assertTrue(resps[1]["result"]["diff_budget"]["enabled"])
        self.assertEqual(resps[2]["result"], {"marker": None})
        self.assertTrue(resps[3]["result"]["actions"]["check"]["read_only"])

    def test_reviewer_evaluate_clean_refused_size_and_rollup(self) -> None:
        app = DiffBudgetApp()
        clean = app.evaluate({
            "pr": {"changed_files": [
                {"path": "src/app.py", "additions": 2, "deletions": 0, "added_bytes": 20},
                {"path": "tests/test_app.py", "additions": 4, "deletions": 0, "added_bytes": 40},
                {"path": "docs/guide.md", "additions": 2000, "deletions": 0, "added_bytes": 4096},
            ]},
            "context": {},
        })
        self.assertEqual(clean["status"], "CLEAN")
        self.assertEqual(clean["details"]["buckets"]["prod"], {"lines": 2, "bytes": 20})

        exceeded = app.evaluate({
            "pr": {"changed_files": [
                {"path": "src/big.py", "additions": 5, "deletions": 1, "added_bytes": 100},
                {"path": "src/small.py", "additions": 2, "deletions": 0, "added_bytes": 20},
            ]},
            "context": {"options": {"max_prod_lines": 6}},
        })
        self.assertEqual(exceeded["status"], "REFUSED_SIZE")
        self.assertEqual(exceeded["details"]["exceeded_bucket"], "prod")
        self.assertEqual(exceeded["details"]["buckets"]["prod"], {"lines": 7, "bytes": 120})
        self.assertEqual(exceeded["details"]["top_files"][0]["path"], "src/big.py")

        rollup = app.evaluate({
            "pr": {"changed_files": [{"path": "src/big.py", "additions": 999, "added_bytes": 50000}]},
            "context": {"is_rollup": True},
        })
        self.assertEqual(rollup["status"], "CLEAN")
        self.assertEqual(rollup["reason"], "rollup")

        rollup_checked = app.evaluate({
            "pr": {"changed_files": [{"path": "src/big.py", "additions": 999, "added_bytes": 50000}]},
            "context": {"is_rollup": True, "options": {"skip_on_rollup": False}},
        })
        self.assertEqual(rollup_checked["status"], "REFUSED_SIZE")

    def test_custom_globs_and_action_check_unified_diff(self) -> None:
        diff = (
            "diff --git a/qa/smoke.py b/qa/smoke.py\n"
            "--- a/qa/smoke.py\n"
            "+++ b/qa/smoke.py\n"
            "@@ -1 +1,3 @@\n"
            "+assert 1 == 1\n"
            "+assert 2 == 2\n"
            "diff --git a/src/gen/out.py b/src/gen/out.py\n"
            "--- a/src/gen/out.py\n"
            "+++ b/src/gen/out.py\n"
            "@@ -1 +1,3 @@\n"
            "+x = 1\n"
            "+y = 2\n"
            "diff --git a/src/core.py b/src/core.py\n"
            "--- a/src/core.py\n"
            "+++ b/src/core.py\n"
            "@@ -1 +1,3 @@\n"
            "+a = 1\n"
            "+b = 2\n"
        )
        parsed = parse_unified_diff(diff)
        self.assertEqual(len(parsed), 3)

        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {}},
            {
                "api_version": 1,
                "id": 2,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "diff_text": diff,
                    "event": {
                        "options": {
                            "max_prod_lines": 2,
                            "test_globs": ["qa/**"],
                            "generated_globs": ["src/gen/**"],
                        }
                    },
                },
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "diff_text": diff,
                    "event": {"options": {"max_prod_lines": 2}},
                },
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        ok_run = resps[1]["result"]
        self.assertTrue(ok_run["ok"])
        self.assertEqual(ok_run["status"], "OK")
        self.assertEqual(ok_run["decision"], "continue")
        self.assertEqual(ok_run["buckets"]["prod"]["lines"], 2)
        self.assertEqual(ok_run["buckets"]["test"]["lines"], 2)
        self.assertEqual(ok_run["buckets"]["zero"]["lines"], 2)

        fail_run = resps[2]["result"]
        self.assertFalse(fail_run["ok"])
        self.assertEqual(fail_run["exit_code"], 5)
        self.assertEqual(fail_run["status"], "PR_TOO_LARGE")
        self.assertEqual(fail_run["decision"], "tighten")
        self.assertEqual(fail_run["verdict"]["status"], "PR_TOO_LARGE")
        self.assertEqual(fail_run["exceeded_bucket"], "prod")

    def test_validation_and_unknown_action(self) -> None:
        app = DiffBudgetApp()
        with self.assertRaises(ProtoError) as ctx:
            app.action_run({"action": "nope", "event": {}})
        self.assertEqual(ctx.exception.code, "UNKNOWN_ACTION")
        with self.assertRaises(ValueError):
            app.evaluate({"pr": {"changed_files": []}, "context": {"options": {"max_prod_lines": -1}}})
        with self.assertRaises(ValueError):
            app.evaluate({"pr": {"changed_files": []}, "context": {"options": {"test_globs": "qa/**"}}})

    def test_manifest_capabilities_and_migration_metadata(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest.get("capabilities"), ["diff_check"])
        self.assertEqual(
            manifest.get("migration"),
            {
                "legacy_role": "reviewer",
                "gate_keys": ["size"],
                "flag_disables": {"docs_only": ["diff-budget"]},
            },
        )

    def test_action_check_falls_back_to_changed_files_and_rollup(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "diff-budget"}},
            {
                "api_version": 1,
                "id": 2,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "diff_text": None,
                    "event": {
                        "pr": {"changed_files": [{"path": "src/big.py", "additions": 5, "deletions": 0, "added_bytes": 100}]},
                        "options": {"max_prod_lines": 3},
                    },
                },
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "diff_text": None,
                    "event": {
                        "pr": {"changed_files": [{"path": "src/ok.py", "additions": 2, "deletions": 0, "added_bytes": 20}]},
                        "options": {"max_prod_lines": 3},
                    },
                },
            },
            {
                "api_version": 1,
                "id": 4,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "diff_text": None,
                    "event": {
                        "is_rollup": True,
                        "pr": {"changed_files": [{"path": "src/big.py", "additions": 999, "added_bytes": 50000}]},
                    },
                },
            },
            {
                "api_version": 1,
                "id": 5,
                "method": "action.run",
                "params": {
                    "action": "check",
                    "diff_text": None,
                    "event": {
                        "is_rollup": True,
                        "pr": {"changed_files": [{"path": "src/big.py", "additions": 999, "added_bytes": 50000}]},
                        "options": {"skip_on_rollup": False},
                    },
                },
            },
            {"api_version": 1, "id": 6, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        exceeded = resps[1]["result"]
        self.assertFalse(exceeded["ok"])
        self.assertEqual(exceeded["status"], "PR_TOO_LARGE")
        self.assertEqual(exceeded["decision"], "tighten")
        self.assertEqual(exceeded["buckets"]["prod"], {"lines": 5, "bytes": 100})

        ok_res = resps[2]["result"]
        self.assertTrue(ok_res["ok"])
        self.assertEqual(ok_res["status"], "OK")
        self.assertEqual(ok_res["decision"], "continue")

        rollup_skip = resps[3]["result"]
        self.assertTrue(rollup_skip["ok"])
        self.assertEqual(rollup_skip["status"], "OK")
        self.assertEqual(rollup_skip["decision"], "continue")

        rollup_fail = resps[4]["result"]
        self.assertFalse(rollup_fail["ok"])
        self.assertEqual(rollup_fail["status"], "PR_TOO_LARGE")
        self.assertEqual(rollup_fail["decision"], "tighten")

    def test_a16_default_byte_limits_raised(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        props = manifest["agent"]["options_schema"]["properties"]
        self.assertEqual(props["max_prod_bytes"]["default"], 49152)
        self.assertEqual(props["max_test_bytes"]["default"], 122880)

        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {}},
            {
                "api_version": 1,
                "id": 2,
                "method": "reviewer.evaluate",
                "params": {
                    "pr": {
                        "changed_files": [
                            {"path": "src/app.py", "additions": 200, "added_bytes": 40000},
                            {"path": "tests/test_app.py", "additions": 400, "added_bytes": 100000},
                        ]
                    },
                    "context": {},
                },
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "reviewer.evaluate",
                "params": {
                    "pr": {
                        "changed_files": [
                            {"path": "src/app.py", "additions": 200, "added_bytes": 49153},
                        ]
                    },
                    "context": {},
                },
            },
            {
                "api_version": 1,
                "id": 4,
                "method": "reviewer.evaluate",
                "params": {
                    "pr": {
                        "changed_files": [
                            {"path": "tests/test_app.py", "additions": 400, "added_bytes": 122881},
                        ]
                    },
                    "context": {},
                },
            },
            {"api_version": 1, "id": 5, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[1]["result"]["status"], "CLEAN")
        self.assertEqual(resps[2]["result"]["status"], "REFUSED_SIZE")
        self.assertEqual(resps[2]["result"]["details"]["exceeded_bucket"], "prod")
        self.assertEqual(resps[3]["result"]["status"], "REFUSED_SIZE")
        self.assertEqual(resps[3]["result"]["details"]["exceeded_bucket"], "test")


if __name__ == "__main__":
    unittest.main()
