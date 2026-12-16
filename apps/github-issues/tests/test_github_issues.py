"""Tests for the github-issues app."""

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

from github_issues_app import ExecResult, GitHubIssuesApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class GitHubIssuesAppTests(unittest.TestCase):
    def _fake_runner(self, responses: list[ExecResult]):
        calls: list[tuple[list[str], str | None]] = []

        def _run(cmd, input_text=None):
            calls.append((list(cmd), input_text))
            return responses.pop(0)

        return _run, calls

    def test_extract_refs_filters_and_dedupes(self) -> None:
        app = GitHubIssuesApp()
        resp, _ = app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        self.assertTrue(resp["ok"])
        self.assertEqual(resp["result"]["provides"], ["tracker"])

        r1, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.extract_refs",
            "params": {"text": "Fixes #12, acme/demo#12, and other/repo#9"},
        })
        self.assertEqual(
            r1["result"]["refs"],
            [
                {"tracker_kind": "github-issues", "key": "acme/demo#12", "raw": "acme/demo#12"},
            ],
        )

        r2, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.extract_refs",
            "params": {
                "text": "Refs #5 and other/repo#9",
                "options": {"repos": ["*"]},
            },
        })
        self.assertEqual(
            r2["result"]["refs"],
            [
                {"tracker_kind": "github-issues", "key": "other/repo#9", "raw": "other/repo#9"},
                {"tracker_kind": "github-issues", "key": "acme/demo#5", "raw": "#5"},
            ],
        )

    def test_validate_open_states(self) -> None:
        runner, _ = self._fake_runner([
            ExecResult(0, json.dumps({"state": "open"}), ""),
            ExecResult(0, json.dumps({"state": "closed"}), ""),
            ExecResult(0, json.dumps({"state": "open", "pull_request": {"url": "x"}}), ""),
            ExecResult(1, "", "not found"),
        ])
        app = GitHubIssuesApp(runner=runner)
        app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })

        ok_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.validate_open",
            "params": {"ref": {"tracker_kind": "github-issues", "key": "acme/demo#12", "raw": "#12"}},
        })
        self.assertTrue(ok_res["result"]["valid"])
        self.assertEqual(ok_res["result"]["state"], "open")

        closed_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.validate_open",
            "params": {"ref": {"tracker_kind": "github-issues", "key": "#13", "raw": "#13"}},
        })
        self.assertFalse(closed_res["result"]["valid"])
        self.assertEqual(closed_res["result"]["error"], "closed/pr")

        pr_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 4,
            "method": "tracker.validate_open",
            "params": {"key": "acme/demo#14"},
        })
        self.assertFalse(pr_res["result"]["valid"])
        self.assertEqual(pr_res["result"]["error"], "closed/pr")

        err_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 5,
            "method": "tracker.validate_open",
            "params": {"key": "acme/demo#15"},
        })
        self.assertFalse(err_res["result"]["valid"])
        self.assertEqual(err_res["result"]["state"], "error")

        bad_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 6,
            "method": "tracker.validate_open",
            "params": {"key": "invalid"},
        })
        self.assertFalse(bad_res["result"]["valid"])
        self.assertEqual(bad_res["result"]["state"], "invalid")

    def test_ensure_plan_tickets_checklist_and_sub_issues(self) -> None:
        runner, calls = self._fake_runner([
            ExecResult(0, json.dumps([[]]), ""),
            ExecResult(0, json.dumps({"number": 10}), ""),
            ExecResult(0, json.dumps({}), ""),
            ExecResult(0, json.dumps([[{"number": 20, "body": "<!-- plan:feat/s4 -->\nfeat/s4"}]]), ""),
            ExecResult(0, json.dumps({"number": 21}), ""),
            ExecResult(0, json.dumps({"number": 22}), ""),
            ExecResult(0, json.dumps({"number": 23}), ""),
            ExecResult(0, json.dumps({"number": 24}), ""),
        ])
        app = GitHubIssuesApp(runner=runner)
        app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })

        chk, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.ensure_plan_tickets",
            "params": {
                "staging_branch": "feat/s2",
                "plan": [
                    {"task_id": "t1", "title": "First"},
                    {"task_id": "t2", "title": "Second"},
                ],
            },
        })
        self.assertTrue(chk["ok"])
        self.assertEqual(chk["result"]["mode"], "checklist")
        self.assertEqual(chk["result"]["parent_id"], "#10")
        self.assertEqual(chk["result"]["slice_tickets"], {"t1": "#10", "t2": "#10"})

        sub, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.ensure_plan_tickets",
            "params": {
                "staging_branch": "feat/s4",
                "plan": [
                    {"task_id": "t1", "title": "One", "branch": "feat/t1", "depends_on": []},
                    {"task_id": "t2", "title": "Two", "branch": "feat/t2", "depends_on": ["t1"]},
                    {"task_id": "t3", "title": "Three", "branch": "feat/t3"},
                    {"task_id": "t4", "title": "Four", "branch": "feat/t4"},
                ],
            },
        })
        self.assertTrue(sub["ok"])
        self.assertEqual(sub["result"]["mode"], "sub_issues")
        self.assertEqual(sub["result"]["parent_id"], "#20")
        self.assertEqual(
            sub["result"]["slice_tickets"],
            {"t1": "#21", "t2": "#22", "t3": "#23", "t4": "#24"},
        )
        self.assertIn("Blocked by: t1", json.loads(calls[5][1])["body"])

    def test_stdio_lifecycle(self) -> None:
        runner, _ = self._fake_runner([
            ExecResult(0, json.dumps({"state": "open"}), ""),
        ])
        app = GitHubIssuesApp(runner=runner)
        frames = [
            {
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
            },
            {
                "api_version": 1,
                "id": 2,
                "method": "tracker.extract_refs",
                "params": {"text": "Fixes #12 and other/repo#9"},
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "tracker.validate_open",
                "params": {"ref": {"tracker_kind": "github-issues", "key": "acme/demo#12", "raw": "#12"}},
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ]
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
        resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
        self.assertTrue(all(r["ok"] for r in resps))
        self.assertEqual(
            resps[1]["result"]["refs"],
            [{"tracker_kind": "github-issues", "key": "acme/demo#12", "raw": "#12"}],
        )
        self.assertTrue(resps[2]["result"]["valid"])
        self.assertTrue(resps[3]["result"]["stopped"])


if __name__ == "__main__":
    unittest.main()
