"""Tests for the github-issues app."""

from __future__ import annotations

import io
import json
import sys
import tempfile
import time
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
        self.assertEqual(resp["result"]["provides"], ["tracker", "guard"])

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


class GitHubIssuesGuardAndEpicTests(unittest.TestCase):
    def _init_app(
        self,
        *,
        runner=None,
        state_dir: Path | None = None,
        repos: list[str] | None = None,
    ) -> tuple[GitHubIssuesApp, dict]:
        app = GitHubIssuesApp(runner=runner)
        init_params: dict = {
            "app": "github-issues",
            "config": {
                "repo": "acme/demo",
                "options": {"repos": repos if repos is not None else ["acme/demo"]},
            },
        }
        if state_dir is not None:
            init_params["env"] = {"state_dir": str(state_dir)}
        resp, _ = app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": init_params,
        })
        self.assertTrue(resp["ok"], resp)
        return app, resp["result"]

    def _guard(
        self,
        app: GitHubIssuesApp,
        tool_name: str,
        *,
        tokens: list[str] | None = None,
        args: dict | None = None,
        context: dict | None = None,
        req_id: int = 2,
    ) -> dict:
        resp, _ = app.handle_frame({
            "api_version": 1,
            "id": req_id,
            "method": "guard.eval",
            "params": {
                "tool_name": tool_name,
                "tokens": tokens or [],
                "args": args,
                "context": context or {},
            },
        })
        self.assertTrue(resp["ok"], resp)
        return resp["result"]

    def _assert_allow(self, result: dict) -> None:
        dec = result.get("decision") or {}
        self.assertEqual(dec.get("action"), "allow", result)

    def _assert_deny(self, result: dict) -> None:
        dec = result.get("decision") or {}
        self.assertEqual(dec.get("action"), "deny", result)
        self.assertTrue(str(dec.get("reason") or "").strip(), result)

    def test_manifest_provides_guard_and_preserves_env(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest.get("provides"), ["tracker", "guard"])
        self.assertEqual(manifest.get("env_allowlist"), ["GH_TOKEN", "GITHUB_TOKEN"])
        self.assertEqual(manifest.get("env_prefixes"), ["GH_"])

        _, init_res = self._init_app()
        self.assertEqual(init_res.get("provides"), ["tracker", "guard"])

    def test_guard_allows_ticket_creation_without_ask_or_deny(self) -> None:
        calls: list[list[str]] = []

        def fail_runner(cmd, input_text=None):
            calls.append(list(cmd))
            raise AssertionError(f"unexpected gh call: {cmd}")

        app, _ = self._init_app(runner=fail_runner)
        ctx = {
            "workspace_id": "ws-1",
            "branch": "feat/no-ticket-yet",
            "task_id": "",
            "active_roles": {"tracker": {"enabled": True}},
        }
        cases = (
            ("run_command", ["gh", "issue", "create", "--title", "New"], None),
            ("run_command", [], {"CommandLine": "gh issue create --title New"}),
            ("slot_exec", [], {"slot_id": "ws-1", "command": ["gh", "issue", "create", "--title", "New"]}),
            (
                "call_mcp_tool",
                [],
                {
                    "ToolName": "slot_exec",
                    "Arguments": {"slot_id": "ws-1", "command": ["gh", "issue", "create", "--body", "hi"]},
                },
            ),
        )
        for tool, toks, args in cases:
            with self.subTest(tool=tool, args=args):
                res = self._guard(app, tool, tokens=toks, args=args, context=ctx)
                self._assert_allow(res)
        self.assertEqual(calls, [])

    def test_extract_refs_branch_patterns_and_ignores_non_tickets(self) -> None:
        app, _ = self._init_app(repos=["acme/demo", "other/repo"])
        positive = (
            ("issue-42", ["acme/demo#42"]),
            ("feat/42-add-guard", ["acme/demo#42"]),
            ("42-hotfix", ["acme/demo#42"]),
            ("fix/issue-42-bug", ["acme/demo#42"]),
            ("Fixes #42 and other/repo#9", ["other/repo#9", "acme/demo#42"]),
        )
        for text, expected in positive:
            with self.subTest(text=text):
                res, _ = app.handle_frame({
                    "api_version": 1,
                    "id": 2,
                    "method": "tracker.extract_refs",
                    "params": {"text": text},
                })
                self.assertTrue(res["ok"], res)
                self.assertEqual([r["key"] for r in res["result"]["refs"]], expected)

        negative = (
            "feat/add-guard",
            "localhost:8080",
            "127.0.0.1:3000",
            "commit e4b5c311",
            "sha256-12345",
            "v1.2.3",
            "2026-12-17",
        )
        for text in negative:
            with self.subTest(negative=text):
                res, _ = app.handle_frame({
                    "api_version": 1,
                    "id": 3,
                    "method": "tracker.extract_refs",
                    "params": {"text": text},
                })
                self.assertTrue(res["ok"], res)
                self.assertEqual(res["result"]["refs"], [])

    def test_validate_open_and_get_tickets_with_parent_epic(self) -> None:
        seen_cmds: list[list[str]] = []

        def api_runner(cmd, input_text=None):
            seen_cmds.append(list(cmd))
            ep = cmd[-1]
            if ep == "repos/acme/demo/issues/42":
                return ExecResult(
                    0,
                    json.dumps({
                        "number": 42,
                        "title": "Add guard",
                        "body": "Problem\npart of other/repo#10\n",
                        "state": "open",
                    }),
                    "",
                )
            if ep == "repos/other/repo/issues/10":
                return ExecResult(
                    0,
                    json.dumps({
                        "number": 10,
                        "title": "Parent epic",
                        "body": "Epic goal",
                        "state": "open",
                    }),
                    "",
                )
            if ep == "repos/acme/demo/issues/43":
                return ExecResult(
                    0,
                    json.dumps({
                        "number": 43,
                        "title": "Self ref",
                        "body": "Part of #43",
                        "state": "open",
                    }),
                    "",
                )
            if ep == "repos/acme/demo/issues/44":
                return ExecResult(
                    0,
                    json.dumps({
                        "number": 44,
                        "title": "Done",
                        "body": "Closed ticket",
                        "state": "closed",
                    }),
                    "",
                )
            return ExecResult(1, "", "gh: Not Found (HTTP 404)")

        app, _ = self._init_app(runner=api_runner, repos=["acme/demo", "other/repo"])

        val_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.validate_open",
            "params": {"key": "acme/demo#42"},
        })
        self.assertTrue(val_res["ok"], val_res)
        vr = val_res["result"]
        self.assertEqual(vr["status"], "VALID")
        self.assertTrue(vr["valid"])
        self.assertEqual(
            vr["tickets"],
            [
                {
                    "key": "acme/demo#42",
                    "title": "Add guard",
                    "body": "Problem\npart of other/repo#10\n",
                    "state": "open",
                    "parent": {
                        "key": "other/repo#10",
                        "title": "Parent epic",
                        "body": "Epic goal",
                        "state": "open",
                    },
                }
            ],
        )

        cmds_before_self = len(seen_cmds)
        self_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.get_tickets",
            "params": {"refs": [{"tracker_kind": "github-issues", "key": "acme/demo#43", "raw": "#43"}]},
        })
        self.assertTrue(self_res["ok"], self_res)
        self.assertEqual(self_res["result"]["status"], "VALID")
        self.assertIsNone(self_res["result"]["tickets"][0]["parent"])
        self.assertEqual(len(seen_cmds) - cmds_before_self, 1)

        closed_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 4,
            "method": "tracker.get_tickets",
            "params": {"refs": [{"tracker_kind": "github-issues", "key": "acme/demo#44", "raw": "#44"}]},
        })
        self.assertEqual(closed_res["result"]["status"], "INVALID")
        self.assertEqual(closed_res["result"]["tickets"][0]["state"], "closed")

        missing_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 5,
            "method": "tracker.get_tickets",
            "params": {"refs": [{"tracker_kind": "github-issues", "key": "acme/demo#99", "raw": "#99"}]},
        })
        self.assertEqual(missing_res["result"]["status"], "INVALID")
        self.assertEqual(missing_res["result"]["tickets"], [])

        infra_app, _ = self._init_app(runner=lambda _c, **_kw: ExecResult(1, "", "HTTP 502 Bad Gateway"))
        infra_res, _ = infra_app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.get_tickets",
            "params": {"refs": [{"tracker_kind": "github-issues", "key": "acme/demo#42", "raw": "#42"}]},
        })
        self.assertEqual(infra_res["result"]["status"], "BLOCKED_INFRA")
        self.assertEqual(infra_res["result"]["tickets"], [])

    def test_guard_context_tickets_and_disabled_tracker_role(self) -> None:
        calls: list[list[str]] = []

        def fail_runner(cmd, input_text=None):
            calls.append(list(cmd))
            raise AssertionError(f"unexpected gh call: {cmd}")

        app, _ = self._init_app(runner=fail_runner)
        open_ticket = {"key": "acme/demo#42", "title": "T", "body": "", "state": "open", "parent": None}
        closed_ticket = {"key": "acme/demo#42", "title": "T", "body": "", "state": "closed", "parent": None}

        self._assert_allow(
            self._guard(
                app,
                "slot_edit",
                args={"path": "src/app.py"},
                context={"active_roles": {"tracker": {"enabled": True}}, "tickets": [open_ticket]},
            )
        )
        self._assert_deny(
            self._guard(
                app,
                "slot_edit",
                args={"path": "src/app.py"},
                context={"active_roles": {"tracker": {"enabled": True}}, "tickets": [closed_ticket]},
            )
        )
        self._assert_allow(
            self._guard(
                app,
                "slot_edit",
                args={"path": "src/app.py"},
                context={"active_roles": {"tracker": {"enabled": False}}, "branch": "feat/no-ticket"},
            )
        )
        self.assertEqual(calls, [])

    def test_guard_pre_edit_gate_and_sub_5ms_state_dir_cache(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sd = Path(tmp) / "state"
            calls: list[list[str]] = []

            def open_runner(cmd, input_text=None):
                calls.append(list(cmd))
                return ExecResult(
                    0,
                    json.dumps({"number": 42, "title": "Open", "body": "", "state": "open"}),
                    "",
                )

            app, _ = self._init_app(runner=open_runner, state_dir=sd)

            # Missing ref in task_id and branch denies on all file-edit tools with 0 API calls.
            for tool in ("slot_edit", "slot_write", "write_file", "edit_file"):
                with self.subTest(missing_ref_tool=tool):
                    self._assert_deny(
                        self._guard(
                            app,
                            tool,
                            args={"path": "src/app.py"},
                            context={"workspace_id": "ws-1", "branch": "feat/no-ref", "task_id": ""},
                        )
                    )
            self._assert_deny(
                self._guard(
                    app,
                    "slot_edit",
                    tokens=["src/app.py"],
                    args=None,
                    context={"workspace_id": "ws-1", "branch": "feat/no-ref", "task_id": ""},
                )
            )
            self.assertEqual(calls, [])

            # First edit with branch ref hits API once and caches in state_dir.
            ctx_open = {
                "workspace_id": "ws-1",
                "branch": "feat/42-add-guard",
                "task_id": "",
                "active_roles": {"tracker": {"enabled": True}},
            }
            self._assert_allow(self._guard(app, "slot_edit", args={"path": "src/a.py"}, context=ctx_open))
            self.assertEqual(len(calls), 1)

            # Second edit in a fresh app instance sharing state_dir uses cache (< 5 ms, 0 API calls).
            fresh_app, _ = self._init_app(runner=open_runner, state_dir=sd)
            t0 = time.perf_counter()
            cached_res = self._guard(fresh_app, "write_file", args={"path": "src/b.py"}, context=ctx_open)
            elapsed_ms = (time.perf_counter() - t0) * 1000.0
            self._assert_allow(cached_res)
            self.assertEqual(len(calls), 1)
            self.assertLess(elapsed_ms, 5.0)

            # Cache is keyed by (workspace_id, branch); a different workspace or branch misses.
            for miss_ctx in (
                {**ctx_open, "workspace_id": "ws-2"},
                {**ctx_open, "branch": "feat/42-other"},
            ):
                calls_before = len(calls)
                self._assert_allow(self._guard(fresh_app, "edit_file", args={"path": "src/c.py"}, context=miss_ctx))
                self.assertEqual(len(calls), calls_before + 1)

            # Closed ticket is denied and never cached as open.
            closed_calls: list[list[str]] = []

            def closed_runner(cmd, input_text=None):
                closed_calls.append(list(cmd))
                return ExecResult(
                    0,
                    json.dumps({"number": 77, "title": "Closed", "body": "", "state": "closed"}),
                    "",
                )

            closed_app, _ = self._init_app(runner=closed_runner, state_dir=sd)
            closed_ctx = {"workspace_id": "ws-closed", "branch": "main", "task_id": "acme/demo#77"}
            self._assert_deny(self._guard(closed_app, "slot_write", args={"path": "src/x.py"}, context=closed_ctx))
            self._assert_deny(self._guard(closed_app, "slot_write", args={"path": "src/x.py"}, context=closed_ctx))
            self.assertEqual(len(closed_calls), 2)

            # Infra failure denies and is never cached.
            infra_calls: list[list[str]] = []

            def infra_runner(cmd, input_text=None):
                infra_calls.append(list(cmd))
                return ExecResult(1, "", "HTTP 401: Bad credentials")

            infra_app, _ = self._init_app(runner=infra_runner, state_dir=sd)
            infra_ctx = {"workspace_id": "ws-infra", "branch": "feat/88-err", "task_id": ""}
            self._assert_deny(self._guard(infra_app, "slot_edit", args={"path": "src/x.py"}, context=infra_ctx))
            self._assert_deny(self._guard(infra_app, "slot_edit", args={"path": "src/x.py"}, context=infra_ctx))
            self.assertEqual(len(infra_calls), 2)

    def test_guard_handles_truncated_shell_wrapper_without_error(self) -> None:
        app, _ = self._init_app()
        ctx = {"workspace_id": "ws-1", "branch": "feat/no-ticket-yet", "task_id": ""}
        for toks, args in (
            (["bash", "-c"], None),
            (["sh", "-c"], None),
            ([], {"CommandLine": "bash -c"}),
            (["gh", "-R"], None),
            (["bash", "-c", "gh issue create --title New"], None),
        ):
            with self.subTest(toks=toks, args=args):
                res = self._guard(app, "run_command", tokens=toks, args=args, context=ctx)
                self._assert_allow(res)


if __name__ == "__main__":
    unittest.main()
