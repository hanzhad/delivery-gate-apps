"""Tests for the human-approval app."""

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

from human_approval import HumanApprovalApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class HumanApprovalAppTests(unittest.TestCase):
    def _run_frames(self, frames: list[dict[str, Any]]) -> list[dict[str, Any]]:
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(HumanApprovalApp(), stdin=stdin, stdout=stdout), 0)
        return [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]

    def test_zero_core_runtime_or_adapters_imports(self) -> None:
        src = (_APP_DIR / "human_approval.py").read_text(encoding="utf-8")
        for forbidden in ("from core", "import core", "from runtime", "import runtime", "from adapters", "import adapters"):
            self.assertNotIn(forbidden, src)

    def test_stdio_initialize_health_and_bypass_marker(self) -> None:
        resps = self._run_frames([
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "human-approval"}},
            {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
            {"api_version": 1, "id": 3, "method": "reviewer.format_rollup_bypass_marker", "params": {}},
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ])
        self.assertTrue(all(r["ok"] for r in resps), resps)
        init = resps[0]["result"]
        self.assertEqual(init["name"], "human-approval")
        self.assertEqual(init["version"], "0.3.0")
        self.assertEqual(init["provides"], ["reviewer"])
        self.assertIs(init.get("run_last"), True)
        self.assertEqual(resps[1]["result"], {"human_approval": {"registered": True, "enabled": True}})
        self.assertEqual(resps[2]["result"], {"marker": None})
        self.assertEqual(resps[3]["result"], {"stopped": True})

    def test_evaluate_approvals_bots_authors_and_sha_matching(self) -> None:
        head = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
        old_sha = "f" * 40
        cases = [
            ("no_reviews", [], {}, "NEEDS_OWNER"),
            (
                "pr_author_self_approval_ignored",
                [{"author": "alice", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"}],
                {},
                "NEEDS_OWNER",
            ),
            (
                "bot_flag_ignored_by_default",
                [{"author": "helper", "is_bot": True, "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"}],
                {},
                "NEEDS_OWNER",
            ),
            (
                "bot_suffix_ignored_by_default",
                [{"author": "ci-app[bot]", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"}],
                {},
                "NEEDS_OWNER",
            ),
            (
                "stale_head_sha_ignored",
                [{"author": "bob", "state": "APPROVED", "commit_oid": old_sha, "submitted_at": "2026-12-15T10:00:00Z"}],
                {},
                "NEEDS_OWNER",
            ),
            (
                "excluded_login_and_marker_ignored",
                [
                    {"author": "carol", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
                    {"author": "dave", "state": "APPROVED", "commit_oid": head, "body": "<!-- bot-review: ok -->", "submitted_at": "2026-12-15T10:01:00Z"},
                ],
                {"exclude_logins": ["carol"], "exclude_body_markers": ["<!-- bot-review:"]},
                "NEEDS_OWNER",
            ),
            (
                "valid_human_approval_exact_sha",
                [{"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"}],
                {},
                "CLEAN",
            ),
            (
                "valid_human_approval_prefix_sha",
                [{"author": "bob", "state": "APPROVED", "commit_oid": head[:7], "submitted_at": "2026-12-15T10:00:00Z"}],
                {},
                "CLEAN",
            ),
            (
                "min_approvals_two_needs_second_human",
                [{"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"}],
                {"min_approvals": 2},
                "NEEDS_OWNER",
            ),
            (
                "min_approvals_two_satisfied",
                [
                    {"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
                    {"author": "carol", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:01:00Z"},
                ],
                {"min_approvals": 2},
                "CLEAN",
            ),
            (
                "ignore_bots_false_accepts_bot",
                [{"author": "ci-app[bot]", "is_bot": True, "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"}],
                {"ignore_bots": False},
                "CLEAN",
            ),
            (
                "active_changes_requested_returns_findings",
                [
                    {"author": "bob", "state": "CHANGES_REQUESTED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
                    {"author": "carol", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:01:00Z"},
                ],
                {},
                "FINDINGS",
            ),
            (
                "changes_requested_superseded_by_approval",
                [
                    {"author": "bob", "state": "CHANGES_REQUESTED", "commit_oid": old_sha, "submitted_at": "2026-12-15T10:00:00Z"},
                    {"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:05:00Z"},
                ],
                {},
                "CLEAN",
            ),
            (
                "dismissed_approval_returns_needs_owner",
                [
                    {"author": "bob", "state": "APPROVED", "commit_oid": head, "submitted_at": "2026-12-15T10:00:00Z"},
                    {"author": "bob", "state": "DISMISSED", "commit_oid": head, "submitted_at": "2026-12-15T10:02:00Z"},
                ],
                {},
                "NEEDS_OWNER",
            ),
        ]
        app = HumanApprovalApp()
        for label, reviews, opts, expected_status in cases:
            with self.subTest(case=label):
                res = app.evaluate({
                    "pr": {"author": "alice", "head_sha": head, "reviews": reviews},
                    "context": {"head_sha": head, "options": opts},
                })
                self.assertEqual(res["status"], expected_status, res)
                if expected_status == "FINDINGS":
                    self.assertEqual(res["finding_commits"], [head])

        with self.assertRaises(ValueError):
            app.evaluate({"context": {}})

    def test_manifest_run_last_option_weakening_and_version(self) -> None:
        manifest_path = _APP_DIR / "app.json"
        raw = manifest_path.read_bytes()
        self.assertNotIn(b"\r\n", raw)
        manifest = json.loads(raw.decode("utf-8"))
        self.assertRegex(manifest["version"], r"^\d+\.\d+\.\d+")
        self.assertIs(manifest.get("run_last"), True)
        ow = manifest.get("option_weakening")
        self.assertIsInstance(ow, dict)
        self.assertEqual(ow.get("min_approvals"), "decrease")
        self.assertEqual(ow.get("ignore_bots"), "false")
        self.assertEqual(ow.get("exclude_logins"), "subset_of_base")
        self.assertEqual(ow.get("exclude_body_markers"), "subset_of_base")
        self.assertEqual(HumanApprovalApp.version, "0.3.0")


if __name__ == "__main__":
    unittest.main()
