"""Tests for the github app."""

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

from github_app import ExecResult, GitHubApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class GitHubAppTests(unittest.TestCase):
    def _fake_runner(self, responses: list[ExecResult]):
        calls: list[tuple[list[str], str | None]] = []

        def _run(cmd, input_text=None):
            calls.append((list(cmd), input_text))
            return responses.pop(0)

        return _run, calls

    def test_initialize_and_guard_rules(self) -> None:
        app = GitHubApp()
        resp, _ = app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {
                "app": "github",
                "config": {"repo": "acme/demo", "options": {"protect_workflows": True}},
            },
        })
        self.assertTrue(resp["ok"])
        self.assertEqual(resp["result"]["provides"], ["forge", "guard"])
        self.assertEqual(resp["result"]["protected_path_globs"], [".github/workflows/**"])

        # Block gh pr merge without --match-head-commit
        d1, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "guard.eval",
            "params": {"tool_name": "run_command", "tokens": ["gh", "pr", "merge", "12"]},
        })
        self.assertEqual(d1["result"]["decision"]["action"], "deny")

        # Ask on gh pr merge with --match-head-commit
        sha = "a" * 40
        d2, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "guard.eval",
            "params": {
                "tool_name": "run_command",
                "tokens": ["gh", "pr", "merge", "12", "--match-head-commit", sha],
            },
        })
        self.assertEqual(d2["result"]["decision"]["action"], "ask")

        # Allow gh pr create inside slot_exec
        d3, _ = app.handle_frame({
            "api_version": 1,
            "id": 4,
            "method": "guard.eval",
            "params": {"tool_name": "slot_exec", "tokens": ["gh", "pr", "create"]},
        })
        self.assertIsNone(d3["result"]["decision"])

    def test_protect_workflows_false_and_tracker_removed(self) -> None:
        app = GitHubApp()
        resp, _ = app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {
                "app": "github",
                "config": {"repo": "acme/demo", "options": {"protect_workflows": False}},
            },
        })
        self.assertTrue(resp["ok"])
        self.assertEqual(resp["result"]["protected_path_globs"], [])

        missing, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.extract_refs",
            "params": {"text": "Fixes #12"},
        })
        self.assertFalse(missing["ok"])
        self.assertEqual(missing["error"]["code"], "METHOD_NOT_FOUND")

    def test_forge_fetch_snapshot_and_squash_merge(self) -> None:
        pr_json = {
            "number": 7,
            "state": "open",
            "draft": False,
            "mergeable": True,
            "head": {"ref": "feat/x", "sha": "b" * 40},
            "base": {"ref": "main", "sha": "c" * 40},
            "title": "Demo PR",
            "body": "Refs acme/demo#12",
            "user": {"login": "alice"},
            "labels": [{"name": "ready"}],
            "reviewDecision": "APPROVED",
        }
        runner, _ = self._fake_runner([
            ExecResult(0, json.dumps(pr_json), ""),
            ExecResult(0, json.dumps([[{"filename": "a.py", "additions": 1, "deletions": 0, "status": "modified", "patch": "@@ -1 +1 @@\n+x=1"}]]), ""),
            ExecResult(0, json.dumps([[{"sha": "b" * 40, "commit": {"message": "feat"}, "parents": [{"sha": "c" * 40}]}]]), ""),
            ExecResult(0, json.dumps([[]]), ""),
            ExecResult(0, json.dumps([[]]), ""),
            ExecResult(0, json.dumps([{"check_runs": [{"name": "ci", "status": "completed", "conclusion": "success"}]}]), ""),
            ExecResult(0, json.dumps([{"workflow_runs": []}]), ""),
            ExecResult(0, json.dumps([[]]), ""),
            ExecResult(0, f"Merged pull request ({'d' * 40})\n", ""),
        ])
        app = GitHubApp(runner=runner)
        snap_resp, _ = app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "forge.fetch_pr_snapshot",
            "params": {"repo": "acme/demo", "pr_number": 7},
        })
        self.assertTrue(snap_resp["ok"])
        self.assertEqual(snap_resp["result"]["number"], 7)
        self.assertEqual(snap_resp["result"]["checks"][0]["name"], "ci")

        merge_resp, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "forge.squash_merge",
            "params": {"repo": "acme/demo", "pr_number": 7, "expected_head_sha": "b" * 40},
        })
        self.assertTrue(merge_resp["result"]["merged"])
        self.assertEqual(merge_resp["result"]["merge_commit_oid"], "d" * 40)

    def test_stdio_lifecycle_and_guard(self) -> None:
        runner, _ = self._fake_runner([
            ExecResult(0, "octocat\n", ""),
        ])
        app = GitHubApp(runner=runner)
        frames = [
            {
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {"app": "github", "config": {"repo": "acme/demo"}},
            },
            {
                "api_version": 1,
                "id": 2,
                "method": "forge.current_actor",
                "params": {},
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "guard.eval",
                "params": {"tool_name": "run_command", "tokens": ["gh", "repo", "delete", "acme/demo"]},
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ]
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
        resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
        self.assertEqual(len(resps), 4)
        self.assertTrue(all(r["ok"] for r in resps))
        self.assertEqual(resps[1]["result"]["actor"], "octocat")
        self.assertEqual(resps[2]["result"]["decision"]["action"], "deny")
        self.assertTrue(resps[3]["result"]["stopped"])


if __name__ == "__main__":
    unittest.main()
