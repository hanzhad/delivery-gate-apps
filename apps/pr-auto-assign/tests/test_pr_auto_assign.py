"""Tests for the pr-auto-assign hook app."""

from __future__ import annotations

import hashlib
import io
import json
import subprocess
import sys
import unittest
from pathlib import Path
from typing import Any

_APP_DIR = Path(__file__).resolve().parents[1]
if str(_APP_DIR) not in sys.path:
    sys.path.insert(0, str(_APP_DIR))

from pr_auto_assign import PrAutoAssignApp, serve_stdio  # noqa: E402


class PrAutoAssignAppTests(unittest.TestCase):
    def _run_frames(
        self, app: PrAutoAssignApp, frames: list[dict[str, Any]]
    ) -> list[dict[str, Any]]:
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
        return [
            json.loads(line) for line in stdout.getvalue().splitlines() if line.strip()
        ]

    def test_initialize_describe_and_shutdown(self) -> None:
        app = PrAutoAssignApp()
        resps = self._run_frames(
            app,
            [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "pr-auto-assign"}},
                {"api_version": 1, "id": 2, "method": "action.describe", "params": {}},
                {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
            ],
        )
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[0]["result"]["name"], "pr-auto-assign")
        self.assertEqual(resps[0]["result"]["provides"], ["hooks"])
        assign_meta = resps[1]["result"]["actions"]["assign"]
        self.assertFalse(assign_meta["read_only"])
        self.assertTrue(assign_meta["mutating"])
        self.assertTrue(resps[2]["result"]["stopped"])

    def test_assign_success(self) -> None:
        seen_cmds: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            seen_cmds.append(cmd)
            return subprocess.CompletedProcess(cmd, 0, "", "")

        app = PrAutoAssignApp(runner=fake_runner)
        resps = self._run_frames(
            app,
            [
                {
                    "api_version": 1,
                    "id": 1,
                    "method": "action.run",
                    "params": {
                        "action": "assign",
                        "event": {
                            "repo": "acme/demo",
                            "pr_number": 42,
                            "read_only": False,
                            "options": {"assignees": ["alice", " bob "]},
                        },
                    },
                },
                {"api_version": 1, "id": 2, "method": "shutdown", "params": {}},
            ],
        )
        self.assertTrue(resps[0]["ok"])
        self.assertEqual(
            resps[0]["result"],
            {"decision": "continue", "reason": "assigned", "verdict": None},
        )
        self.assertEqual(
            seen_cmds,
            [["gh", "pr", "edit", "42", "--repo", "acme/demo", "--add-assignee", "alice,bob"]],
        )

    def test_assign_skips_when_read_only_or_missing_inputs(self) -> None:
        called = False

        def fail_if_called(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            nonlocal called
            called = True
            return subprocess.CompletedProcess(cmd, 0, "", "")

        app = PrAutoAssignApp(runner=fail_if_called)
        cases = [
            {"repo": "acme/demo", "pr_number": 1, "read_only": True, "options": {"assignees": ["alice"]}},
            {"repo": "acme/demo", "pr_number": 1, "options": {}},
            {"repo": "acme/demo", "pr_number": 1, "options": {"assignees": ["", "   "]}},
            {"repo": "", "pr_number": 1, "options": {"assignees": ["alice"]}},
            {"repo": "acme/demo", "pr_number": None, "options": {"assignees": ["alice"]}},
            {"repo": "acme/demo", "pr_number": True, "options": {"assignees": ["alice"]}},
            {"repo": "acme/demo", "pr_number": " ", "options": {"assignees": ["alice"]}},
        ]
        for idx, event in enumerate(cases, 1):
            resp, should_exit = app.handle_frame(
                {
                    "api_version": 1,
                    "id": idx,
                    "method": "action.run",
                    "params": {"action": "assign", "event": event},
                }
            )
            self.assertFalse(should_exit)
            self.assertTrue(resp["ok"], event)
            self.assertEqual(
                resp["result"],
                {"decision": "continue", "reason": "skipped", "verdict": None},
                event,
            )
        self.assertFalse(called)

    def test_assign_failure_and_os_error_tighten_blocked_infra(self) -> None:
        def failing_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            return subprocess.CompletedProcess(cmd, 1, "", "gh auth required\n")

        app_fail = PrAutoAssignApp(runner=failing_runner)
        resp_fail, _ = app_fail.handle_frame(
            {
                "api_version": 1,
                "id": 1,
                "method": "action.run",
                "params": {
                    "action": "assign",
                    "event": {
                        "repo": "acme/demo",
                        "pr_number": 7,
                        "options": {"assignees": ["alice"]},
                    },
                },
            }
        )
        self.assertTrue(resp_fail["ok"])
        self.assertEqual(
            resp_fail["result"],
            {
                "decision": "tighten",
                "reason": "gh auth required",
                "verdict": {
                    "exit_code": 7,
                    "status": "BLOCKED_INFRA",
                    "allow_admin": False,
                    "reason": "gh auth required",
                    "details": {},
                },
            },
        )

        def raising_runner(_cmd: list[str]) -> subprocess.CompletedProcess[str]:
            raise OSError("gh not found")

        app_os = PrAutoAssignApp(runner=raising_runner)
        resp_os, _ = app_os.handle_frame(
            {
                "api_version": 1,
                "id": 2,
                "method": "action.run",
                "params": {
                    "action": "assign",
                    "event": {
                        "repo": "acme/demo",
                        "pr_number": 7,
                        "options": {"assignees": ["alice"]},
                    },
                },
            }
        )
        self.assertTrue(resp_os["ok"])
        self.assertEqual(resp_os["result"]["decision"], "tighten")
        self.assertEqual(resp_os["result"]["reason"], "gh not found")
        self.assertEqual(resp_os["result"]["verdict"]["exit_code"], 7)
        self.assertEqual(resp_os["result"]["verdict"]["status"], "BLOCKED_INFRA")
        self.assertFalse(resp_os["result"]["verdict"]["allow_admin"])

    def test_unknown_action_and_manifest_file_hash(self) -> None:
        app = PrAutoAssignApp()
        resp, _ = app.handle_frame(
            {
                "api_version": 1,
                "id": 1,
                "method": "action.run",
                "params": {"action": "other", "event": {}},
            }
        )
        self.assertFalse(resp["ok"])
        self.assertEqual(resp["error"]["code"], "UNKNOWN_ACTION")

        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        script_bytes = (_APP_DIR / "pr_auto_assign.py").read_bytes()
        self.assertNotIn(b"\r\n", script_bytes)
        self.assertEqual(
            manifest["files"]["pr_auto_assign.py"],
            hashlib.sha256(script_bytes).hexdigest(),
        )


if __name__ == "__main__":
    unittest.main()
