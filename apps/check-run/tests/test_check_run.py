"""Tests for the check-run app."""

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
        sys.path.insert(0, str(_p))

from check_run import CheckRunApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class CheckRunAppTests(unittest.TestCase):
    def _run_frames(self, frames: list[dict[str, Any]]) -> list[dict[str, Any]]:
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(CheckRunApp(), stdin=stdin, stdout=stdout), 0)
        return [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]

    def test_initialize_health_and_bypass_marker(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "ci"}},
            {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
            {"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": {}},
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[0]["result"]["provides"], ["reviewer"])
        self.assertEqual(resps[0]["result"]["priority"], 20)
        self.assertTrue(resps[1]["result"]["check_run"]["enabled"])
        self.assertEqual(resps[2]["result"], {"marker": None})

    def test_require_ci_behavior(self) -> None:
        app = CheckRunApp()
        no_checks = app.evaluate({"pr": {"checks": []}, "context": {"options": {"require_ci": True}}})
        self.assertEqual(no_checks["status"], "FINDINGS")
        self.assertEqual(no_checks["verdict_status"], "FIX_CI")

        skipped_only = app.evaluate({
            "pr": {"checks": [{"name": "ci", "status": "completed", "conclusion": "skipped"}]},
            "context": {"options": {"require_ci": True}},
        })
        self.assertEqual(skipped_only["status"], "FINDINGS")

        waiting = app.evaluate({
            "pr": {"checks": [{"name": "ci", "status": "in_progress", "conclusion": None}]},
            "context": {"options": {"require_ci": True}},
        })
        self.assertEqual(waiting["status"], "WAIT")
        self.assertEqual(waiting["verdict_status"], "WAIT_CI")

        passing = app.evaluate({
            "pr": {"checks": [
                {"name": "ci", "status": "completed", "conclusion": "success"},
                {"name": "opt", "status": "completed", "conclusion": "skipped"},
            ]},
            "context": {"options": {"require_ci": True}},
        })
        self.assertEqual(passing["status"], "CLEAN")

    def test_require_lint_and_lint_check_steps(self) -> None:
        app = CheckRunApp()
        no_match = app.evaluate({
            "pr": {"checks": [{"name": "build", "status": "completed", "conclusion": "success"}]},
            "context": {"options": {"require_lint": True}},
        })
        self.assertEqual(no_match["status"], "FINDINGS")
        self.assertEqual(no_match["verdict_status"], "FIX_CI")

        regex_match = app.evaluate({
            "pr": {"checks": [{"name": "Python Linter", "status": "completed", "conclusion": "success"}]},
            "context": {"options": {"require_lint": True}},
        })
        self.assertEqual(regex_match["status"], "CLEAN")

        step_fail = app.evaluate({
            "pr": {"checks": [{
                "name": "ci",
                "status": "completed",
                "conclusion": "success",
                "steps": [{"name": "ruff", "status": "completed", "conclusion": "failure"}],
            }]},
            "context": {"options": {"require_lint": True, "lint_check": "ruff"}},
        })
        self.assertEqual(step_fail["status"], "FINDINGS")
        self.assertEqual(step_fail["verdict_status"], "FIX_CI")

        step_ok = app.evaluate({
            "pr": {"checks": [{
                "name": "ci",
                "status": "completed",
                "conclusion": "success",
                "steps": [{"name": "ruff", "status": "completed", "conclusion": "success"}],
            }]},
            "context": {"options": {"require_lint": True, "lint_check": "ruff"}},
        })
        self.assertEqual(step_ok["status"], "CLEAN")

    def test_names_name_and_allow_commit_status(self) -> None:
        app = CheckRunApp()
        checks = [
            {"name": "legacy-status", "status": "completed", "conclusion": "failure", "is_commit_status": True},
            {"name": "unit", "status": "completed", "conclusion": "success"},
            {"name": "e2e", "status": "completed", "conclusion": "success"},
        ]
        ignored = app.evaluate({
            "pr": {"checks": checks},
            "context": {"options": {"require_ci": True, "allow_commit_status": False}},
        })
        self.assertEqual(ignored["status"], "CLEAN")

        included = app.evaluate({
            "pr": {"checks": checks},
            "context": {"options": {"require_ci": True, "allow_commit_status": True}},
        })
        self.assertEqual(included["status"], "FINDINGS")

        named_ok = app.evaluate({
            "pr": {"checks": checks},
            "context": {"options": {"names": ["unit"], "name": "e2e"}},
        })
        self.assertEqual(named_ok["status"], "CLEAN")

        named_wait = app.evaluate({
            "pr": {"checks": checks},
            "context": {"options": {"names": ["unit", "missing"]}},
        })
        self.assertEqual(named_wait["status"], "WAIT")
        self.assertEqual(named_wait["verdict_status"], "WAIT_CI")

    def test_health_returns_active_config_summary(self) -> None:
        default_resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "ci"}},
            {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
            {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in default_resps), default_resps)
        default_summary = default_resps[1]["result"]["check_run"]
        self.assertTrue(default_summary["registered"])
        self.assertTrue(default_summary["enabled"])
        self.assertIs(default_summary["require_ci"], False)
        self.assertIs(default_summary["require_lint"], False)
        self.assertEqual(default_summary["names"], [])
        self.assertIs(default_summary["allow_commit_status"], False)

        cfg_resps = self._run_frames([
            {
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {
                    "app": "ci",
                    "config": {
                        "options": {
                            "require_ci": True,
                            "require_lint": True,
                            "names": ["unit", "e2e"],
                            "allow_commit_status": True,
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
                        "require_ci": False,
                        "require_lint": True,
                        "names": ["ruff"],
                        "allow_commit_status": False,
                    }
                },
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in cfg_resps), cfg_resps)
        init_summary = cfg_resps[1]["result"]["check_run"]
        self.assertIs(init_summary["require_ci"], True)
        self.assertIs(init_summary["require_lint"], True)
        self.assertEqual(init_summary["names"], ["unit", "e2e"])
        self.assertIs(init_summary["allow_commit_status"], True)

        override_summary = cfg_resps[2]["result"]["check_run"]
        self.assertIs(override_summary["require_ci"], False)
        self.assertIs(override_summary["require_lint"], True)
        self.assertEqual(override_summary["names"], ["ruff"])
        self.assertIs(override_summary["allow_commit_status"], False)

    def test_empty_checks_without_explicit_options_returns_wait(self) -> None:
        app = CheckRunApp()
        empty_res = app.evaluate({"pr": {"checks": []}, "context": {}})
        self.assertEqual(empty_res["status"], "WAIT")

        filtered_empty = app.evaluate({
            "pr": {
                "checks": [
                    {"name": "legacy-status", "status": "completed", "conclusion": "success", "is_commit_status": True}
                ]
            },
            "context": {"options": {"allow_commit_status": False}},
        })
        self.assertEqual(filtered_empty["status"], "WAIT")

        passing = app.evaluate({
            "pr": {"checks": [{"name": "ci", "status": "completed", "conclusion": "success"}]},
            "context": {},
        })
        self.assertEqual(passing["status"], "CLEAN")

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
                "gate_keys": ["ci", "lint"],
                "flag_disables": {"docs_only": ["ci", "lint"]},
            },
        )
        self.assertEqual(CheckRunApp.version, "0.3.0")
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "check-run"}},
            {"api_version": 1, "id": 2, "method": "shutdown", "params": {}},
        ])
        self.assertEqual(resps[0]["result"]["version"], "0.3.0")


if __name__ == "__main__":
    unittest.main()
