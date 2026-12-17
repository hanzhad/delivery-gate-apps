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

    def test_manifest_version_required_option_and_option_weakening(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertRegex(manifest["version"], r"^\d+\.\d+\.\d+")
        props = manifest["agent"]["options_schema"]["properties"]
        self.assertIn("required", props)
        self.assertEqual(props["required"]["type"], "boolean")
        self.assertIs(props["required"]["default"], True)
        self.assertEqual(manifest["option_weakening"]["required"], "false")
        self.assertEqual(manifest["option_weakening"]["repos"], "subset_of_base")

        app = GitHubIssuesApp()
        resp, _ = app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        self.assertTrue(resp["ok"])
        self.assertEqual(resp["result"]["version"], "0.3.0")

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

    def test_extract_refs_ignores_hex_colors(self) -> None:
        app = GitHubIssuesApp()
        app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        res, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.extract_refs",
            "params": {
                "text": "color: #123456; border: #000000; bg: #ff00aa; badge: #123abc; fixes #42 and acme/demo#7."
            },
        })
        self.assertTrue(res["ok"])
        self.assertEqual(
            [r["key"] for r in res["result"]["refs"]],
            ["acme/demo#7", "acme/demo#42"],
        )

    def test_tracker_health_reports_healthy_and_blocked_infra(self) -> None:
        healthy_calls: list[list[str]] = []

        def healthy_runner(cmd, input_text=None):
            healthy_calls.append(list(cmd))
            return ExecResult(0, "github.com: Logged in to github.com as alice", "")

        app_ok = GitHubIssuesApp(runner=healthy_runner)
        app_ok.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        h_ok, _ = app_ok.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.health",
            "params": {"repo": "acme/demo"},
        })
        self.assertTrue(h_ok["ok"])
        self.assertTrue(healthy_calls)
        self.assertIn(
            str(h_ok["result"].get("status") or "").upper(),
            ("OK", "HEALTHY", "READY"),
        )
        self.assertIsNot(h_ok["result"].get("ok"), False)

        auth_runner, _ = self._fake_runner([
            ExecResult(1, "", "You are not logged into any GitHub hosts. Run gh auth login"),
        ])
        app_auth = GitHubIssuesApp(runner=auth_runner)
        app_auth.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        h_auth, _ = app_auth.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.health",
            "params": {"repo": "acme/demo"},
        })
        self.assertTrue(h_auth["ok"])
        self.assertEqual(h_auth["result"]["status"], "BLOCKED_INFRA")
        self.assertTrue(h_auth["result"].get("error") or h_auth["result"].get("reason"))

        def missing_gh(cmd, input_text=None):
            raise FileNotFoundError("gh")

        app_missing = GitHubIssuesApp(runner=missing_gh)
        app_missing.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        h_missing, _ = app_missing.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.health",
            "params": {"repo": "acme/demo"},
        })
        self.assertTrue(h_missing["ok"])
        self.assertEqual(h_missing["result"]["status"], "BLOCKED_INFRA")
        self.assertTrue(h_missing["result"].get("error") or h_missing["result"].get("reason"))

    def test_validate_open_states(self) -> None:
        runner, _ = self._fake_runner([
            ExecResult(0, json.dumps({"state": "open"}), ""),
            ExecResult(0, json.dumps({"state": "closed"}), ""),
            ExecResult(0, json.dumps({"state": "open", "pull_request": {"url": "x"}}), ""),
            ExecResult(1, "", "gh: Not Found (HTTP 404)"),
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
        self.assertEqual(ok_res["result"]["status"], "VALID")
        self.assertEqual(ok_res["result"]["state"], "open")

        closed_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.validate_open",
            "params": {"ref": {"tracker_kind": "github-issues", "key": "#13", "raw": "#13"}},
        })
        self.assertFalse(closed_res["result"]["valid"])
        self.assertEqual(closed_res["result"]["status"], "INVALID")
        self.assertEqual(closed_res["result"]["error"], "closed/pr")

        pr_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 4,
            "method": "tracker.validate_open",
            "params": {"key": "acme/demo#14"},
        })
        self.assertFalse(pr_res["result"]["valid"])
        self.assertEqual(pr_res["result"]["status"], "INVALID")
        self.assertEqual(pr_res["result"]["error"], "closed/pr")

        missing_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 5,
            "method": "tracker.validate_open",
            "params": {"key": "acme/demo#15"},
        })
        self.assertFalse(missing_res["result"]["valid"])
        self.assertEqual(missing_res["result"]["status"], "INVALID")

        bad_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 6,
            "method": "tracker.validate_open",
            "params": {"key": "invalid"},
        })
        self.assertFalse(bad_res["result"]["valid"])
        self.assertEqual(bad_res["result"]["status"], "INVALID")
        self.assertEqual(bad_res["result"]["state"], "invalid")

    def test_validate_open_enforces_repos_and_reports_blocked_infra(self) -> None:
        runner, calls = self._fake_runner([
            ExecResult(0, json.dumps({"state": "open"}), ""),
            ExecResult(0, json.dumps({"state": "open"}), ""),
            ExecResult(1, "", "HTTP 401: Bad credentials"),
            ExecResult(1, "", "error connecting to api.github.com"),
            ExecResult(1, "", "HTTP 502: Bad Gateway"),
        ])
        app = GitHubIssuesApp(runner=runner)
        app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {
                "app": "github-issues",
                "config": {"repo": "acme/demo", "options": {"repos": ["acme/demo"]}},
            },
        })

        out_of_scope, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.validate_open",
            "params": {"key": "other/repo#9"},
        })
        self.assertFalse(out_of_scope["result"]["valid"])
        self.assertEqual(out_of_scope["result"]["status"], "INVALID")
        self.assertEqual(len(calls), 0)

        override_denied, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.validate_open",
            "params": {"key": "acme/demo#12", "options": {"repos": ["other/repo"]}},
        })
        self.assertFalse(override_denied["result"]["valid"])
        self.assertEqual(override_denied["result"]["status"], "INVALID")
        self.assertEqual(len(calls), 0)

        override_allowed, _ = app.handle_frame({
            "api_version": 1,
            "id": 4,
            "method": "tracker.validate_open",
            "params": {"key": "other/repo#9", "options": {"repos": ["other/repo"]}},
        })
        self.assertTrue(override_allowed["result"]["valid"])
        self.assertEqual(override_allowed["result"]["status"], "VALID")

        wildcard_allowed, _ = app.handle_frame({
            "api_version": 1,
            "id": 5,
            "method": "tracker.validate_open",
            "params": {"key": "other/repo#10", "options": {"repos": ["*"]}},
        })
        self.assertTrue(wildcard_allowed["result"]["valid"])
        self.assertEqual(wildcard_allowed["result"]["status"], "VALID")

        for idx in (6, 7, 8):
            infra_res, _ = app.handle_frame({
                "api_version": 1,
                "id": idx,
                "method": "tracker.validate_open",
                "params": {"key": "acme/demo#12"},
            })
            self.assertFalse(infra_res["result"]["valid"])
            self.assertEqual(infra_res["result"]["status"], "BLOCKED_INFRA")

        def missing_gh(cmd, input_text=None):
            raise FileNotFoundError("gh")

        app_missing = GitHubIssuesApp(runner=missing_gh)
        app_missing.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        cli_missing, _ = app_missing.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.validate_open",
            "params": {"key": "acme/demo#12"},
        })
        self.assertFalse(cli_missing["result"]["valid"])
        self.assertEqual(cli_missing["result"]["status"], "BLOCKED_INFRA")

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
        self.assertEqual(chk["result"]["parent_id"], "acme/demo#10")
        self.assertEqual(
            chk["result"]["slice_tickets"],
            {"t1": "acme/demo#10", "t2": "acme/demo#10"},
        )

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
        self.assertEqual(sub["result"]["parent_id"], "acme/demo#20")
        for tid, num in (("t1", 21), ("t2", 22), ("t3", 23), ("t4", 24)):
            self.assertIn(sub["result"]["slice_tickets"][tid], (f"#{num}", f"acme/demo#{num}"))
        self.assertIn("Blocked by: t1", json.loads(calls[5][1])["body"])

    def test_ensure_plan_tickets_len_one_and_idempotent_checklist(self) -> None:
        # len == 1 writes task details to the parent ticket and returns owner/repo#N parent_id.
        runner1, calls1 = self._fake_runner([
            ExecResult(0, json.dumps([[]]), ""),
            ExecResult(0, json.dumps({"number": 10, "body": "<!-- plan:feat/s1 -->\nfeat/s1"}), ""),
            ExecResult(0, json.dumps({}), ""),
        ])
        app1 = GitHubIssuesApp(runner=runner1)
        app1.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        one_res, _ = app1.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.ensure_plan_tickets",
            "params": {
                "staging_branch": "feat/s1",
                "plan": [{"task_id": "t1", "title": "Single slice", "branch": "feat/t1"}],
            },
        })
        self.assertTrue(one_res["ok"])
        self.assertEqual(one_res["result"]["mode"], "checklist")
        self.assertEqual(one_res["result"]["parent_id"], "acme/demo#10")
        self.assertEqual(one_res["result"]["slice_tickets"], {"t1": "acme/demo#10"})
        written_bodies = [json.loads(inp)["body"] for _, inp in calls1 if inp]
        self.assertTrue(any("t1" in b and "Single slice" in b for b in written_bodies))

        # Re-running checklist when - [x] is already checked makes no PATCH and preserves - [x].
        existing_body = (
            "<!-- plan:feat/s2 -->\nfeat/s2\n"
            "- [x] t1: First (Part of acme/demo#10)\n"
            "- [ ] t2: Second (Part of acme/demo#10)"
        )
        runner2, calls2 = self._fake_runner([
            ExecResult(0, json.dumps([[{"number": 10, "body": existing_body}]]), ""),
        ])
        app2 = GitHubIssuesApp(runner=runner2)
        app2.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        idem_res, _ = app2.handle_frame({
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
        self.assertTrue(idem_res["ok"])
        self.assertEqual(idem_res["result"]["parent_id"], "acme/demo#10")
        self.assertFalse(any("PATCH" in cmd for cmd, _ in calls2))

        # Adding a third task preserves - [x] on t1.
        runner3, calls3 = self._fake_runner([
            ExecResult(0, json.dumps([[{"number": 10, "body": existing_body}]]), ""),
            ExecResult(0, json.dumps({}), ""),
        ])
        app3 = GitHubIssuesApp(runner=runner3)
        app3.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "github-issues", "config": {"repo": "acme/demo"}},
        })
        upd_res, _ = app3.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.ensure_plan_tickets",
            "params": {
                "staging_branch": "feat/s2",
                "plan": [
                    {"task_id": "t1", "title": "First"},
                    {"task_id": "t2", "title": "Second"},
                    {"task_id": "t3", "title": "Third"},
                ],
            },
        })
        self.assertTrue(upd_res["ok"])
        patch_bodies = [json.loads(inp)["body"] for cmd, inp in calls3 if "PATCH" in cmd and inp]
        self.assertEqual(len(patch_bodies), 1)
        self.assertIn("- [x] t1: First", patch_bodies[0])
        self.assertIn("- [ ] t3: Third", patch_bodies[0])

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
