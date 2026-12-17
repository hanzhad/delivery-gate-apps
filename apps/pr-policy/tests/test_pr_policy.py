"""Tests for the pr-policy app."""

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

from pr_policy_app import PrPolicyApp  # noqa: E402
from shared.dg_proto import ProtoError, serve_stdio  # noqa: E402


class PrPolicyAppTests(unittest.TestCase):
    def _run_frames(self, frames: list[dict[str, Any]]) -> list[dict[str, Any]]:
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(PrPolicyApp(), stdin=stdin, stdout=stdout), 0)
        return [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]

    def test_initialize_health_and_metadata(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "pr-policy", "config": {"default_branch": "main"}}},
            {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
            {"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": {}},
            {"api_version": 1, "id": 4, "method": "action.describe", "params": {}},
            {"api_version": 1, "id": 5, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        init = resps[0]["result"]
        self.assertEqual(init["provides"], ["reviewer", "hooks"])
        self.assertEqual(init["priority"], 950)
        self.assertTrue(init["run_last"])
        self.assertTrue(init["evaluates_on_findings"])
        self.assertTrue(resps[1]["result"]["pr_policy"]["enabled"])
        self.assertEqual(resps[2]["result"], {"marker": None})
        self.assertTrue(resps[3]["result"]["actions"]["validate_staging_branch"]["read_only"])

    def test_circuit_breaker_and_null_disable(self) -> None:
        app = PrPolicyApp()
        tripped = app.evaluate({
            "pr": {"base_ref": "main", "body": "", "labels": [], "changed_files": []},
            "context": {
                "finding_commits": ["a" * 40, "b" * 40, "c" * 40, "a" * 40],
                "options": {"max_review_rejections": 2},
            },
        })
        self.assertEqual(tripped["status"], "CIRCUIT_BREAKER")
        self.assertEqual(tripped["details"]["finding_rounds"], 3)

        disabled = app.evaluate({
            "pr": {"base_ref": "main", "body": "", "labels": [], "changed_files": []},
            "context": {
                "finding_commits": ["a" * 40, "b" * 40, "c" * 40, "d" * 40],
                "options": {"max_review_rejections": None},
            },
        })
        self.assertEqual(disabled["status"], "CLEAN")

    def test_needs_owner_protected_paths_and_require_owner_labels(self) -> None:
        app = PrPolicyApp()
        path_hit = app.evaluate({
            "pr": {"base_ref": "main", "body": "", "labels": [], "changed_files": [{"path": ".github/workflows/ci.yml"}]},
            "context": {"options": {"protected_path_globs": [".github/workflows/**"]}},
        })
        self.assertEqual(path_hit["status"], "NEEDS_OWNER")
        self.assertEqual(path_hit["owner_causes"], ["protected_paths"])
        self.assertTrue(path_hit["receipt_eligible"])

        label_hit = app.evaluate({
            "pr": {"base_ref": "main", "body": "", "labels": ["Needs-Owner"], "changed_files": [{"path": "src/a.py"}]},
            "context": {"options": {"require_owner_labels": ["needs-owner"]}},
        })
        self.assertEqual(label_hit["status"], "NEEDS_OWNER")
        self.assertEqual(label_hit["owner_causes"], ["no_review_label"])
        self.assertFalse(label_hit["receipt_eligible"])

        both = app.evaluate({
            "pr": {"base_ref": "main", "body": "", "labels": ["Hold"], "changed_files": [{"path": "infra/main.tf"}]},
            "context": {"options": {"protected_path_globs": ["infra/**"], "require_owner_labels": ["hold"]}},
        })
        self.assertEqual(both["owner_causes"], ["protected_paths", "no_review_label"])
        self.assertFalse(both["receipt_eligible"])

    def test_ready_no_merge_modes_and_clean(self) -> None:
        app = PrPolicyApp()
        self.assertEqual(
            app.evaluate({
                "pr": {"base_ref": "main", "body": "", "labels": [], "changed_files": []},
                "context": {"options": {"merge_policy": "manual"}},
            })["status"],
            "READY_NO_MERGE",
        )
        self.assertEqual(
            app.evaluate({
                "pr": {"base_ref": "main", "body": "", "labels": [], "changed_files": []},
                "context": {"options": {"merge_policy": "staging_only"}},
            })["status"],
            "READY_NO_MERGE",
        )
        self.assertEqual(
            app.evaluate({
                "pr": {"base_ref": "staging/feat", "body": "", "labels": [], "changed_files": []},
                "context": {"options": {"merge_policy": "staging_only"}},
            })["status"],
            "CLEAN",
        )
        self.assertEqual(
            app.evaluate({
                "pr": {"base_ref": "main", "body": "", "labels": ["Manual-Merge"], "changed_files": []},
                "context": {"options": {"manual_merge_labels": ["manual-merge"]}},
            })["status"],
            "READY_NO_MERGE",
        )
        directive = app.evaluate({
            "pr": {"base_ref": "main", "body": "Notes\n<!-- GATE: merge = manual -->", "labels": [], "changed_files": []},
            "context": {},
        })
        self.assertEqual(directive["status"], "READY_NO_MERGE")
        self.assertTrue(directive["receipt_eligible"])

        ignored_directive = app.evaluate({
            "pr": {"base_ref": "main", "body": "<!-- gate: merge = manual -->", "labels": [], "changed_files": []},
            "context": {"options": {"honor_body_manual_directive": False}},
        })
        self.assertEqual(ignored_directive["status"], "CLEAN")

    def test_validate_staging_branch_action_and_errors(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"config": {"default_branch": "main", "options": {"protected_branch_globs": ["release/*"]}}}},
            {"api_version": 1, "id": 2, "method": "action.run", "params": {"action": "validate_staging_branch", "event": {"branch": "staging/v3"}}},
            {"api_version": 1, "id": 3, "method": "action.run", "params": {"action": "validate_staging_branch", "event": {"branch": "main"}}},
            {"api_version": 1, "id": 4, "method": "action.run", "params": {"action": "validate_staging_branch", "event": {"branch": "release/1.0"}}},
            {"api_version": 1, "id": 5, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[1]["result"]["decision"], "continue")
        self.assertTrue(resps[1]["result"]["valid"])
        self.assertEqual(resps[2]["result"]["decision"], "tighten")
        self.assertEqual(resps[2]["result"]["verdict"]["status"], "FIX_CONTRACT")
        self.assertEqual(resps[3]["result"]["decision"], "tighten")

        app = PrPolicyApp()
        with self.assertRaises(ProtoError) as ctx:
            app.action_run({"action": "bad", "event": {}})
        self.assertEqual(ctx.exception.code, "UNKNOWN_ACTION")
        with self.assertRaises(ValueError):
            app.evaluate({"pr": {"base_ref": "main"}, "context": {"options": {"merge_policy": "invalid"}}})

    def test_health_returns_active_policy_summary(self) -> None:
        default_resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "pr-policy"}},
            {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
            {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in default_resps), default_resps)
        default_summary = default_resps[1]["result"]["pr_policy"]
        self.assertTrue(default_summary["registered"])
        self.assertTrue(default_summary["enabled"])
        self.assertEqual(default_summary["merge_policy"], "auto")
        self.assertEqual(default_summary["max_review_rejections"], 3)
        default_count_key = (
            "protected_path_globs_count"
            if "protected_path_globs_count" in default_summary
            else "protected_path_globs"
        )
        self.assertIsInstance(default_summary[default_count_key], int)
        self.assertEqual(default_summary[default_count_key], 0)

        cfg_resps = self._run_frames([
            {
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {
                    "app": "pr-policy",
                    "config": {
                        "options": {
                            "merge_policy": "staging_only",
                            "max_review_rejections": 5,
                            "protected_path_globs": ["infra/**", "deploy/**"],
                        }
                    },
                },
            },
            {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
            {
                "api_version": 1,
                "id": 3,
                "method": "reviewer.health",
                "params": {
                    "options": {
                        "merge_policy": "manual",
                        "max_review_rejections": None,
                        "protected_path_globs": ["secrets/**"],
                    }
                },
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in cfg_resps), cfg_resps)
        init_summary = cfg_resps[1]["result"]["pr_policy"]
        self.assertEqual(init_summary["merge_policy"], "staging_only")
        self.assertEqual(init_summary["max_review_rejections"], 5)
        init_count_key = (
            "protected_path_globs_count"
            if "protected_path_globs_count" in init_summary
            else "protected_path_globs"
        )
        self.assertIsInstance(init_summary[init_count_key], int)
        self.assertEqual(init_summary[init_count_key], 2)

        override_summary = cfg_resps[2]["result"]["pr_policy"]
        self.assertEqual(override_summary["merge_policy"], "manual")
        self.assertIsNone(override_summary["max_review_rejections"])
        ovr_count_key = (
            "protected_path_globs_count"
            if "protected_path_globs_count" in override_summary
            else "protected_path_globs"
        )
        self.assertIsInstance(override_summary[ovr_count_key], int)
        self.assertEqual(override_summary[ovr_count_key], 1)

    def test_manifest_migration_and_version(self) -> None:
        manifest_path = _APP_DIR / "app.json"
        raw = manifest_path.read_bytes()
        self.assertNotIn(b"\r\n", raw)
        manifest = json.loads(raw.decode("utf-8"))
        self.assertRegex(manifest["version"], r"^\d+\.\d+\.\d+")
        self.assertEqual(
            manifest.get("migration"),
            {
                "legacy_role": "reviewer",
                "gate_keys": ["merge_policy"],
                "gate_key_aliases": {"max_auto_review_rejections": "max_review_rejections"},
            },
        )
        self.assertEqual(PrPolicyApp.version, "0.3.0")
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "pr-policy"}},
            {"api_version": 1, "id": 2, "method": "shutdown", "params": {}},
        ])
        self.assertEqual(resps[0]["result"]["version"], "0.3.0")


if __name__ == "__main__":
    unittest.main()
