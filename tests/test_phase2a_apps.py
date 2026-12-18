"""Phase 2A unit tests for declarative app.json manifests, github compare, and WorkspacePort VCS methods."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any

REPO_ROOT = Path(__file__).resolve().parents[1]
for _p in (
    str(REPO_ROOT),
    str(REPO_ROOT / "scripts"),
    str(REPO_ROOT / "apps" / "github"),
    str(REPO_ROOT / "apps" / "local-worktree"),
    str(REPO_ROOT / "apps" / "agent-devcontainers-orchestrator"),
):
    if _p not in sys.path:
        sys.path.insert(0, _p)

import build_index  # noqa: E402
from agent_devcontainers_orchestrator import AgentDevcontainersOrchestratorApp  # noqa: E402
from github_app import ExecResult as GhExecResult, GitHubApp  # noqa: E402
from local_worktree import LocalWorktreeApp  # noqa: E402


def _git(cwd: Path, *args: str) -> str:
    proc = subprocess.run(
        ["git", "-C", str(cwd), *args],
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=True,
    )
    return proc.stdout.strip()


def _rpc(app: Any, method: str, params: dict[str, Any]) -> dict[str, Any]:
    resp, _ = app.handle_frame(
        {"api_version": 1, "id": 1, "method": method, "params": params}
    )
    if not resp.get("ok"):
        raise RuntimeError(resp.get("error", {}).get("message", "rpc failed"))
    return resp["result"]


class DeclarativeManifestsAndIndexTests(unittest.TestCase):
    def test_all_app_manifests_declare_env_and_guard_metadata_with_lf(self) -> None:
        expected_env = {
            "github": (["GH_TOKEN", "GITHUB_TOKEN"], ["GH_"]),
            "linear": (["LINEAR_API_KEY"], ["LINEAR_"]),
            "auto-review": ([], ["AUTO_REVIEW_"]),
            "local-worktree": ([], []),
            "agent-devcontainers-orchestrator": ([], ["AGENT_DEVCONTAINERS_", "DEVCONTAINER_ORCHESTRATOR_"]),
            "antigravity": ([], []),
            "self-review": ([], []),
            "starter": ([], []),
        }
        for app_name, (allowlist, prefixes) in expected_env.items():
            path = REPO_ROOT / "apps" / app_name / "app.json"
            raw = path.read_bytes()
            self.assertNotIn(b"\r\n", raw, f"{app_name}/app.json must use LF")
            data = json.loads(raw.decode("utf-8"))
            self.assertEqual(data["env_allowlist"], allowlist, app_name)
            self.assertEqual(data["env_prefixes"], prefixes, app_name)
            for item in [*data["env_allowlist"], *data["env_prefixes"]]:
                self.assertIsInstance(item, str)
                self.assertTrue(item, f"{app_name} has empty env entry")

        gh = json.loads((REPO_ROOT / "apps" / "github" / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(
            gh["guard"],
            {"trigger_tools": [], "trigger_commands": ["gh"], "needs_tickets": False},
        )

        lw = json.loads((REPO_ROOT / "apps" / "local-worktree" / "app.json").read_text(encoding="utf-8"))
        self.assertIsInstance(lw["guard"], dict)
        self.assertIn("write_file", lw["guard"]["mutating_tools"])
        self.assertIn("write_file", lw["guard"]["coordinator_blocked_tools"])
        self.assertIn("run_command", lw["guard"]["exec_tools"])
        self.assertTrue(lw["guard"]["protected_paths"])
        self.assertIsInstance(lw["guard"]["sensitive_keys"], list)

        ds = json.loads((REPO_ROOT / "apps" / "agent-devcontainers-orchestrator" / "app.json").read_text(encoding="utf-8"))
        self.assertIn("slot_exec", ds["guard"]["exec_tools"])
        self.assertIn("exec", ds["guard"]["exec_tools"])
        self.assertEqual(ds["guard"]["sensitive_keys"], ["lease_token"])
        self.assertEqual(
            ds["guard"]["mutating_tools"],
            ["slot_write", "slot_edit", "slot_put", "write", "edit", "put"],
        )
        self.assertEqual(
            ds["guard"]["coordinator_blocked_tools"],
            ["slot_write", "slot_edit", "slot_put", "write", "edit", "put"],
        )
        self.assertIn("slot_acquire", ds["guard"]["mcp_tool_suffixes"])
        self.assertIn("exec", ds["guard"]["mcp_tool_suffixes"])

        ag = json.loads((REPO_ROOT / "apps" / "antigravity" / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(
            ag["guard"]["protected_paths"],
            [".gemini/config/plugins/delivery-gate/**", ".agents/rules/dg-*.md", ".agents/skills/dg-*/**"],
        )
        self.assertIn("write_file", ag["guard"]["mutating_tools"])
        self.assertIn("multi_replace_file_content", ag["guard"]["mutating_tools"])
        self.assertEqual(ag["guard"]["coordinator_blocked_tools"], [])
        self.assertEqual(ag["guard"]["payload_mapping"]["tool_call"], {"keys": ["toolCall"], "name_keys": ["name"], "args_keys": ["args"]})
        self.assertEqual(
            ag["guard"]["payload_mapping"]["mcp_wrapper"],
            {"tool": "call_mcp_tool", "name_keys": ["ToolName", "tool_name", "name"], "args_keys": ["Arguments", "arguments"]},
        )
        self.assertEqual(ag["guard"]["response_mapping"]["check"], {"ask": "force_ask"})
        self.assertEqual(
            ag["guard"]["response_mapping"]["stop"],
            {"deny": "continue", "allow": "allow"},
        )

    def test_index_emits_default_apps_and_default_harness(self) -> None:
        idx_path = REPO_ROOT / "index.json"
        self.assertNotIn(b"\r\n", idx_path.read_bytes())
        idx = json.loads(idx_path.read_text(encoding="utf-8"))
        self.assertEqual(
            idx["default_apps"],
            ["github", "check-run", "pr-policy"],
        )
        self.assertEqual(idx["default_harness"], "antigravity")
        ok, msg = build_index.check_index(REPO_ROOT)
        self.assertTrue(ok, msg)
        with self.assertRaises(ValueError):
            build_index.compile_index(REPO_ROOT, default_apps=["nonexistent-app"])


class GitHubCompareTests(unittest.TestCase):
    def test_compare_commits_returns_files_and_changed_files(self) -> None:
        api_payload = {
            "files": [
                {
                    "filename": "src/app.py",
                    "additions": 2,
                    "deletions": 1,
                    "status": "renamed",
                    "previous_filename": "src/old.py",
                    "patch": "@@ -1 +1,2 @@\n-x = 1\n+x = 2\n+y = 3",
                }
            ]
        }

        def runner(_cmd, input_text=None):
            return GhExecResult(0, json.dumps(api_payload), "")

        app = GitHubApp(runner=runner)
        res = _rpc(
            app,
            "forge.compare_commits",
            {"repo": "acme/demo", "base_oid": "a" * 40, "head_oid": "b" * 40},
        )
        self.assertIn("files", res)
        self.assertIn("changed_files", res)
        self.assertEqual(res["files"], res["changed_files"])
        self.assertEqual(res["files"][0]["path"], "src/app.py")
        self.assertEqual(res["files"][0]["previous_path"], "src/old.py")
        self.assertEqual(res["files"][0]["added_bytes"], len("x = 2") + len("y = 3"))


class LocalWorktreeVcsTests(unittest.TestCase):
    def _setup_repos(self, tmp_path: Path) -> tuple[Path, Path, LocalWorktreeApp, str, str]:
        bare = tmp_path / "origin.git"
        _git(tmp_path, "init", "--bare", str(bare))
        repo = tmp_path / "repo"
        repo.mkdir()
        _git(repo, "init", "-b", "main")
        _git(repo, "config", "user.email", "test@example.com")
        _git(repo, "config", "user.name", "Test User")
        (repo / "a.txt").write_text("base\n", encoding="utf-8")
        (repo / "ren.txt").write_text("rename me\n", encoding="utf-8")
        (repo / "del.txt").write_text("delete me\n", encoding="utf-8")
        _git(repo, "add", ".")
        _git(repo, "commit", "-m", "initial")
        _git(repo, "remote", "add", "origin", str(bare))
        _git(repo, "push", "-u", "origin", "main")
        _git(bare, "symbolic-ref", "HEAD", "refs/heads/main")
        base_sha = _git(repo, "rev-parse", "HEAD")

        app = LocalWorktreeApp()
        _rpc(
            app,
            "initialize",
            {
                "app": "local-worktree",
                "config": {"repo": "acme/demo", "default_branch": "main", "project_root": str(repo)},
                "env": {"state_dir": str(tmp_path / "state")},
            },
        )
        lease = _rpc(app, "workspace.acquire", {"project_root": str(repo), "holder": "agent", "session_id": "s1"})
        return bare, repo, app, lease["workspace_id"], base_sha

    def test_vcs_operations_and_compare_commits(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            bare, repo, app, wid, base_sha = self._setup_repos(tmp_path)

            co = _rpc(
                app,
                "workspace.checkout",
                {"project_root": str(repo), "workspace_id": wid, "branch": "feat/p2a", "start_point": "origin/main", "create": True},
            )
            self.assertEqual(co, {"ok": True, "branch": "feat/p2a"})

            # Commit 1: rename + delete + add
            _rpc(app, "workspace.exec", {"project_root": str(repo), "workspace_id": wid, "command": ["git", "mv", "ren.txt", "renamed.txt"]})
            _rpc(app, "workspace.exec", {"project_root": str(repo), "workspace_id": wid, "command": ["git", "rm", "del.txt"]})
            _rpc(app, "workspace.fs_write", {"project_root": str(repo), "workspace_id": wid, "path": "new.txt", "content": "hello\nworld\n"})
            _rpc(app, "workspace.exec", {"project_root": str(repo), "workspace_id": wid, "command": ["git", "add", "new.txt"]})
            _rpc(app, "workspace.exec", {"project_root": str(repo), "workspace_id": wid, "command": ["git", "commit", "-m", "first\n\nbody line"]})

            # Commit 2: modify a.txt
            _rpc(app, "workspace.fs_write", {"project_root": str(repo), "workspace_id": wid, "path": "a.txt", "content": "feature change\n"})
            _rpc(app, "workspace.exec", {"project_root": str(repo), "workspace_id": wid, "command": ["git", "add", "a.txt"]})
            _rpc(app, "workspace.exec", {"project_root": str(repo), "workspace_id": wid, "command": ["git", "commit", "-m", "second"]})
            head_sha = _rpc(app, "workspace.exec", {"project_root": str(repo), "workspace_id": wid, "command": ["git", "rev-parse", "HEAD"]})["stdout"].strip()

            log_res = _rpc(app, "workspace.commit_log", {"project_root": str(repo), "workspace_id": wid, "base_ref": "origin/main"})
            self.assertEqual(len(log_res["commits"]), 2)
            self.assertEqual(log_res["commits"][0]["message"], "first\n\nbody line")
            self.assertEqual(log_res["commits"][0]["parents"], [base_sha])
            self.assertEqual(log_res["commits"][1]["message"], "second")

            cmp_res = _rpc(
                app,
                "workspace.compare_commits",
                {"project_root": str(repo), "workspace_id": wid, "base_oid": base_sha, "head_oid": head_sha},
            )
            by_path = {f["path"]: f for f in cmp_res["files"]}
            self.assertEqual(by_path["new.txt"]["status"], "added")
            self.assertEqual(by_path["new.txt"]["additions"], 2)
            self.assertEqual(by_path["new.txt"]["added_bytes"], len("hello") + len("world"))
            self.assertEqual(by_path["renamed.txt"]["status"], "renamed")
            self.assertEqual(by_path["renamed.txt"]["previous_path"], "ren.txt")
            self.assertEqual(by_path["del.txt"]["status"], "removed")
            self.assertEqual(by_path["a.txt"]["status"], "modified")
            self.assertEqual(by_path["a.txt"]["deletions"], 1)

            self.assertTrue(_rpc(app, "workspace.is_ancestor", {"project_root": str(repo), "workspace_id": wid, "ancestor_ref": "origin/main", "descendant_ref": "HEAD"})["is_ancestor"])

            # Push feature branch, then advance origin/main cleanly on an unrelated file
            self.assertEqual(_rpc(app, "workspace.push", {"project_root": str(repo), "workspace_id": wid, "branch": "feat/p2a"}), {"ok": True})
            (repo / "main_only.txt").write_text("upstream\n", encoding="utf-8")
            _git(repo, "add", "main_only.txt")
            _git(repo, "commit", "-m", "upstream main")
            _git(repo, "push", "origin", "main")

            self.assertEqual(_rpc(app, "workspace.fetch", {"project_root": str(repo), "workspace_id": wid, "ref": "main"}), {"ok": True})
            self.assertFalse(_rpc(app, "workspace.is_ancestor", {"project_root": str(repo), "workspace_id": wid, "ancestor_ref": "origin/main", "descendant_ref": "HEAD"})["is_ancestor"])
            rb_ok = _rpc(app, "workspace.rebase", {"project_root": str(repo), "workspace_id": wid, "onto_ref": "origin/main"})
            self.assertEqual(rb_ok["exit_code"], 0)
            self.assertTrue(_rpc(app, "workspace.is_ancestor", {"project_root": str(repo), "workspace_id": wid, "ancestor_ref": "origin/main"})["is_ancestor"])
            self.assertEqual(_rpc(app, "workspace.push", {"project_root": str(repo), "workspace_id": wid, "branch": "feat/p2a", "force_with_lease": True}), {"ok": True})
            self.assertTrue(_git(bare, "rev-parse", "refs/heads/feat/p2a"))

            # Rebase conflict returns non-zero exit_code without raising
            (repo / "a.txt").write_text("conflicting main\n", encoding="utf-8")
            _git(repo, "add", "a.txt")
            _git(repo, "commit", "-m", "main conflict")
            _git(repo, "push", "origin", "main")
            _rpc(app, "workspace.fetch", {"project_root": str(repo), "workspace_id": wid, "ref": "main"})
            rb_bad = _rpc(app, "workspace.rebase", {"project_root": str(repo), "workspace_id": wid, "onto_ref": "origin/main"})
            self.assertNotEqual(rb_bad["exit_code"], 0)
            _rpc(app, "workspace.exec", {"project_root": str(repo), "workspace_id": wid, "command": ["git", "rebase", "--abort"]})

            # @main denies mutating git operations
            resp, _ = app.handle_frame({
                "api_version": 1,
                "id": 99,
                "method": "workspace.push",
                "params": {"project_root": str(repo), "workspace_id": "@main", "branch": "main"},
            })
            self.assertFalse(resp["ok"])

            # Reject leading-dash, empty, or whitespace git arguments
            bad_calls = [
                ("workspace.commit_log", {"project_root": str(repo), "workspace_id": wid, "base_ref": "--exec=bad"}),
                ("workspace.compare_commits", {"project_root": str(repo), "workspace_id": wid, "base_oid": "-n", "head_oid": head_sha}),
                ("workspace.fetch", {"project_root": str(repo), "workspace_id": wid, "remote": "--upload-pack=evil", "ref": "main"}),
                ("workspace.checkout", {"project_root": str(repo), "workspace_id": wid, "branch": "-b"}),
                ("workspace.is_ancestor", {"project_root": str(repo), "workspace_id": wid, "ancestor_ref": "--all"}),
                ("workspace.rebase", {"project_root": str(repo), "workspace_id": wid, "onto_ref": "--exec=evil"}),
                ("workspace.push", {"project_root": str(repo), "workspace_id": wid, "branch": "bad branch"}),
                ("workspace.push", {"project_root": str(repo), "workspace_id": wid, "branch": ""}),
            ]
            for method, params in bad_calls:
                bad_resp, _ = app.handle_frame({"api_version": 1, "id": 100, "method": method, "params": params})
                self.assertFalse(bad_resp["ok"], (method, params))

    def test_compare_commits_decodes_c_quoted_empty_added_paths(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            _, repo, app, wid, base_sha = self._setup_repos(tmp_path)
            blob = subprocess.run(
                ["git", "-C", str(repo), "hash-object", "-w", "--stdin"],
                input=b"",
                capture_output=True,
                check=True,
            ).stdout.decode("utf-8").strip()
            wt_path = Path(_rpc(app, "workspace.status", {"project_root": str(repo), "workspace_id": wid})["leases"][0]["worktree_path"])
            base_tree = _git(wt_path, "rev-parse", f"{base_sha}^{{tree}}")
            base_entries = subprocess.run(
                ["git", "-C", str(wt_path), "ls-tree", base_tree],
                capture_output=True,
                check=True,
            ).stdout
            tree_in = base_entries + f'100644 blob {blob}\tcaf\u00e9.txt\n100644 blob {blob}\ta"b.txt\n'.encode("utf-8")
            new_tree = subprocess.run(
                ["git", "-C", str(wt_path), "mktree"],
                input=tree_in,
                capture_output=True,
                check=True,
            ).stdout.decode("utf-8").strip()
            head_sha = _git(wt_path, "commit-tree", new_tree, "-p", base_sha, "-m", "add quoted empty files")

            cmp_res = _rpc(
                app,
                "workspace.compare_commits",
                {"project_root": str(repo), "workspace_id": wid, "base_oid": base_sha, "head_oid": head_sha},
            )
            by_path = {f["path"]: f for f in cmp_res["files"]}
            self.assertEqual(set(by_path), {"café.txt", 'a"b.txt'})
            self.assertEqual(by_path["café.txt"]["status"], "added")
            self.assertEqual(by_path['a"b.txt']["status"], "added")


class AgentDevcontainersOrchestratorVcsTests(unittest.TestCase):
    def test_vcs_methods_run_via_exec_cmd(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = Path(tmp) / "state"
            git_cmds: list[list[str]] = []
            tok = "b" * 64
            sha1, sha2 = "1" * 40, "2" * 40

            def fake_runner(cmd, **kwargs):
                if "acquire" in cmd:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({"ok": True, "slot_id": "slot-9", "holder": "h", "branch": "main", "state": "active", "lease_token": tok}),
                        "",
                    )
                if "fs" in cmd and "log" in cmd:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({
                            "target": "slot-9",
                            "commits": [{"sha": sha2, "parents": [sha1], "message": "[test-writer] add test\n\nmore\n"}],
                        }),
                        "",
                    )
                if "fs" in cmd and "compare" in cmd:
                    diff = (
                        "diff --git a/tests/test_x.py b/tests/test_x.py\n"
                        "new file mode 100644\n"
                        "--- /dev/null\n"
                        "+++ b/tests/test_x.py\n"
                        "@@ -0,0 +1 @@\n"
                        "+assert True\n"
                    )
                    return subprocess.CompletedProcess(cmd, 0, json.dumps({"target": "slot-9", "diff": diff, "truncated": False}), "")
                if "exec" in cmd:
                    idx = cmd.index("--")
                    inner = cmd[idx + 1 :]
                    git_cmds.append(inner)
                    sub = inner[1]
                    if sub == "log":
                        out = f"\x1e{sha2}\x1f{sha1}\x1f[test-writer] add test\n\nmore\n"
                        return subprocess.CompletedProcess(cmd, 0, json.dumps({"exit_code": 0, "stdout": out, "stderr": ""}), "")
                    if sub == "diff":
                        diff = (
                            "diff --git a/tests/test_x.py b/tests/test_x.py\n"
                            "new file mode 100644\n"
                            "--- /dev/null\n"
                            "+++ b/tests/test_x.py\n"
                            "@@ -0,0 +1 @@\n"
                            "+assert True\n"
                        )
                        return subprocess.CompletedProcess(cmd, 0, json.dumps({"exit_code": 0, "stdout": diff, "stderr": ""}), "")
                    if sub == "merge-base":
                        return subprocess.CompletedProcess(cmd, 0, json.dumps({"exit_code": 1, "stdout": "", "stderr": ""}), "")
                    if sub == "rebase":
                        return subprocess.CompletedProcess(cmd, 0, json.dumps({"exit_code": 1, "stdout": "", "stderr": "CONFLICT"}), "")
                    return subprocess.CompletedProcess(cmd, 0, json.dumps({"exit_code": 0, "stdout": "", "stderr": ""}), "")
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True}), "")

            app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
            _rpc(app, "initialize", {"app": "agent-devcontainers-orchestrator", "config": {"options": {"transport": "docker"}}, "env": {"state_dir": str(state_dir)}})
            _rpc(app, "workspace.acquire", {"project_root": "/projects/demo", "holder": "h", "session_id": "s"})

            logs = _rpc(app, "workspace.commit_log", {"project_root": "/projects/demo", "workspace_id": "slot-9", "base_ref": "origin/main"})
            self.assertEqual(logs["commits"], [{"sha": sha2, "message": "[test-writer] add test\n\nmore", "parents": [sha1]}])

            cmp_res = _rpc(app, "workspace.compare_commits", {"project_root": "/projects/demo", "workspace_id": "slot-9", "base_oid": sha1, "head_oid": sha2})
            self.assertEqual(cmp_res["files"][0]["path"], "tests/test_x.py")
            self.assertEqual(cmp_res["files"][0]["status"], "added")
            self.assertEqual(cmp_res["files"][0]["added_bytes"], len("assert True"))

            self.assertEqual(_rpc(app, "workspace.fetch", {"project_root": "/projects/demo", "workspace_id": "slot-9", "ref": "main"}), {"ok": True})
            self.assertEqual(_rpc(app, "workspace.checkout", {"project_root": "/projects/demo", "workspace_id": "slot-9", "branch": "feat/x", "start_point": "origin/main", "create": True}), {"ok": True, "branch": "feat/x"})
            self.assertEqual(_rpc(app, "workspace.is_ancestor", {"project_root": "/projects/demo", "workspace_id": "slot-9", "ancestor_ref": "origin/main"}), {"is_ancestor": False})
            rb = _rpc(app, "workspace.rebase", {"project_root": "/projects/demo", "workspace_id": "slot-9", "onto_ref": "origin/main"})
            self.assertEqual(rb, {"exit_code": 1, "stdout": "", "stderr": "CONFLICT"})
            self.assertEqual(_rpc(app, "workspace.push", {"project_root": "/projects/demo", "workspace_id": "slot-9", "branch": "feat/x", "force_with_lease": True}), {"ok": True})

            self.assertIn(["git", "checkout", "-B", "feat/x", "origin/main"], git_cmds)
            self.assertIn(["git", "fetch", "--", "origin", "main"], git_cmds)
            self.assertIn(["git", "push", "--force-with-lease", "--", "origin", "feat/x"], git_cmds)

            resp, _ = app.handle_frame({
                "api_version": 1,
                "id": 99,
                "method": "workspace.fetch",
                "params": {"project_root": "/projects/demo", "workspace_id": "@main", "ref": "main"},
            })
            self.assertFalse(resp["ok"])

            bad_calls = [
                ("workspace.commit_log", {"project_root": "/projects/demo", "workspace_id": "slot-9", "base_ref": "--option"}),
                ("workspace.compare_commits", {"project_root": "/projects/demo", "workspace_id": "slot-9", "base_oid": sha1, "head_oid": "--option"}),
                ("workspace.fetch", {"project_root": "/projects/demo", "workspace_id": "slot-9", "ref": "-x"}),
                ("workspace.checkout", {"project_root": "/projects/demo", "workspace_id": "slot-9", "branch": "feat/x", "start_point": "--orphan"}),
                ("workspace.is_ancestor", {"project_root": "/projects/demo", "workspace_id": "slot-9", "ancestor_ref": sha1, "descendant_ref": "-n"}),
                ("workspace.rebase", {"project_root": "/projects/demo", "workspace_id": "slot-9", "onto_ref": "--exec=evil"}),
                ("workspace.push", {"project_root": "/projects/demo", "workspace_id": "slot-9", "remote": "-o", "branch": "feat/x"}),
            ]
            for method, params in bad_calls:
                bad_resp, _ = app.handle_frame({"api_version": 1, "id": 100, "method": method, "params": params})
                self.assertFalse(bad_resp["ok"], (method, params))

    def test_compare_commits_decodes_c_quoted_empty_added_paths(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = Path(tmp) / "state"
            tok = "c" * 64
            sha1, sha2 = "1" * 40, "2" * 40
            diff = (
                'diff --git "a/caf\\303\\251.txt" "b/caf\\303\\251.txt"\n'
                "new file mode 100644\n"
                "index 0000000..e69de29\n"
                'diff --git "a/a\\"b.txt" "b/a\\"b.txt"\n'
                "new file mode 100644\n"
                "index 0000000..e69de29\n"
            )

            def fake_runner(cmd, **kwargs):
                if "acquire" in cmd:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({"ok": True, "slot_id": "slot-q", "holder": "h", "branch": "main", "state": "active", "lease_token": tok}),
                        "",
                    )
                if "fs" in cmd and "compare" in cmd:
                    return subprocess.CompletedProcess(
                        cmd, 0, json.dumps({"target": "slot-q", "diff": diff, "truncated": False}), ""
                    )
                if "exec" in cmd:
                    return subprocess.CompletedProcess(
                        cmd, 0, json.dumps({"exit_code": 0, "stdout": diff, "stderr": ""}), ""
                    )
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True}), "")

            app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
            _rpc(app, "initialize", {"app": "agent-devcontainers-orchestrator", "config": {"options": {"transport": "docker"}}, "env": {"state_dir": str(state_dir)}})
            _rpc(app, "workspace.acquire", {"project_root": "/projects/demo", "holder": "h", "session_id": "s"})
            cmp_res = _rpc(
                app,
                "workspace.compare_commits",
                {"project_root": "/projects/demo", "workspace_id": "slot-q", "base_oid": sha1, "head_oid": sha2},
            )
            self.assertEqual([f["path"] for f in cmp_res["files"]], ["café.txt", 'a"b.txt'])
            self.assertTrue(all(f["status"] == "added" for f in cmp_res["files"]))


if __name__ == "__main__":
    unittest.main()
