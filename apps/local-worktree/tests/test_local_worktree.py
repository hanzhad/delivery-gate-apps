"""Tests for the local-worktree app."""

from __future__ import annotations

import io
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from local_worktree import LocalWorktreeApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


def _git(cwd: Path, *args: str) -> str:
    proc = subprocess.run(
        ["git", "-C", str(cwd), *args],
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=True,
    )
    return proc.stdout.strip()


class LocalWorktreeAppTests(unittest.TestCase):
    def _init_repo(self, root: Path) -> None:
        _git(root, "init", "-b", "main")
        _git(root, "config", "user.email", "test@example.com")
        _git(root, "config", "user.name", "Test User")
        (root / "hello.txt").write_text("hello world\n", encoding="utf-8")
        _git(root, "add", "hello.txt")
        _git(root, "commit", "-m", "init")

    def _call(self, app: LocalWorktreeApp, method: str, params: dict) -> dict:
        resp, _ = app.handle_frame(
            {"api_version": 1, "id": 1, "method": method, "params": params}
        )
        self.assertTrue(resp["ok"], resp)
        return resp["result"]

    def test_zero_core_or_adapters_imports(self) -> None:
        src = (_APP_DIR / "local_worktree.py").read_text(encoding="utf-8")
        self.assertNotIn("from core", src)
        self.assertNotIn("import core", src)
        self.assertNotIn("from adapters", src)
        self.assertNotIn("import adapters", src)

    def test_stdio_lifecycle_worktree_fs_and_guard(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            repo.mkdir()
            self._init_repo(repo)
            state_dir = tmp_path / "state"

            app = LocalWorktreeApp()
            init_res = self._call(
                app,
                "initialize",
                {
                    "app": "local-worktree",
                    "config": {
                        "repo": "acme/demo",
                        "default_branch": "main",
                        "project_root": str(repo),
                        "options": {},
                    },
                    "env": {"state_dir": str(state_dir)},
                },
            )
            self.assertEqual(init_res["provides"], ["workspace", "guard"])

            lease = self._call(
                app,
                "workspace.acquire",
                {"project_root": str(repo), "holder": "agent", "session_id": "sess-1"},
            )
            wid = lease["workspace_id"]
            self.assertEqual(lease["state"], "active")

            # @main read-only inspection
            read_main = self._call(
                app,
                "workspace.fs_read",
                {"project_root": str(repo), "workspace_id": "@main", "path": "hello.txt"},
            )
            self.assertEqual(read_main["content"], "hello world\n")

            # Write and edit inside isolated worktree
            wr = self._call(
                app,
                "workspace.fs_write",
                {
                    "project_root": str(repo),
                    "workspace_id": wid,
                    "path": "notes.txt",
                    "content": "line one\nline two\n",
                },
            )
            self.assertTrue(wr["ok"])
            ed = self._call(
                app,
                "workspace.fs_edit",
                {
                    "project_root": str(repo),
                    "workspace_id": wid,
                    "path": "notes.txt",
                    "edits": [{"old_string": "line two", "new_string": "line 2"}],
                    "expected_sha256": wr["sha256"],
                },
            )
            self.assertEqual(ed["replacements"], 1)

            grep_res = self._call(
                app,
                "workspace.fs_grep",
                {"project_root": str(repo), "workspace_id": wid, "pattern": "line 2"},
            )
            self.assertEqual(len(grep_res["matches"]), 1)

            glob_res = self._call(
                app,
                "workspace.fs_glob",
                {"project_root": str(repo), "workspace_id": wid, "pattern": "*.txt"},
            )
            self.assertIn("notes.txt", glob_res["paths"])

            ex = self._call(
                app,
                "workspace.exec",
                {
                    "project_root": str(repo),
                    "workspace_id": wid,
                    "command": ["git", "checkout", "-b", "feat/demo"],
                },
            )
            self.assertEqual(ex["exit_code"], 0)
            v_lease = self._call(
                app,
                "workspace.verify_session_lease",
                {
                    "project_root": str(repo),
                    "head_ref": "feat/demo",
                    "session_id": "sess-1",
                },
            )
            self.assertTrue(v_lease["valid"])

            # Guard blocks host checkout writes and local-leases access
            g_deny_lease = self._call(
                app,
                "guard.eval",
                {
                    "tool_name": "write_file",
                    "tokens": [],
                    "args": {"TargetFile": str(state_dir / "local-leases" / f"{wid}.json")},
                    "context": {"project_root": str(repo), "state_dir": str(state_dir)},
                },
            )
            self.assertEqual(g_deny_lease["decision"]["action"], "deny")

            g_deny_host = self._call(
                app,
                "guard.eval",
                {
                    "tool_name": "write_file",
                    "tokens": [],
                    "args": {"TargetFile": str(repo / "hello.txt")},
                    "context": {"project_root": str(repo), "state_dir": str(state_dir)},
                },
            )
            self.assertEqual(g_deny_host["decision"]["action"], "deny")

            # Park and discard-release
            parked = self._call(
                app,
                "workspace.park",
                {"project_root": str(repo), "workspace_id": wid, "holder": "agent"},
            )
            self.assertEqual(parked["state"], "parked")
            rel = self._call(
                app,
                "workspace.release",
                {
                    "project_root": str(repo),
                    "workspace_id": wid,
                    "holder": "agent",
                    "discard": True,
                },
            )
            self.assertTrue(rel["released"])

    def test_stdio_roundtrip(self) -> None:
        frames = [
            {"api_version": 1, "id": 1, "method": "initialize", "params": {}},
            {
                "api_version": 1,
                "id": 2,
                "method": "workspace.resolve_project_root",
                "params": {"raw_path": "."},
            },
            {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
        ]
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(LocalWorktreeApp(), stdin=stdin, stdout=stdout), 0)
        resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
        self.assertEqual(len(resps), 3)
        self.assertTrue(all(r["ok"] for r in resps))

    def test_guard_coordinator_barrier_and_custom_worktrees_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            repo.mkdir()
            self._init_repo(repo)
            state_dir = tmp_path / "state"
            custom_wt = repo / ".wt"

            app = LocalWorktreeApp()
            self._call(
                app,
                "initialize",
                {
                    "app": "local-worktree",
                    "config": {
                        "repo": "acme/demo",
                        "default_branch": "main",
                        "project_root": str(repo),
                        "options": {"worktrees_dir": ".wt"},
                    },
                    "env": {"state_dir": str(state_dir)},
                },
            )
            wt_file = str(custom_wt / "acme__demo" / "wt-1" / "app.py")
            default_wt_file = str(state_dir / "worktrees" / "acme__demo" / "wt-1" / "app.py")

            # Worker (is_coordinator=False) may write inside custom and default worktrees_dir.
            for target in (wt_file, default_wt_file):
                worker_ok = self._call(
                    app,
                    "guard.eval",
                    {
                        "tool_name": "write_file",
                        "tokens": [],
                        "args": {"TargetFile": target},
                        "context": {
                            "project_root": str(repo),
                            "state_dir": str(state_dir),
                            "is_coordinator": False,
                        },
                    },
                )
                self.assertIsNone(worker_ok["decision"])

            # Coordinator is blocked on mutating tools targeting worktrees_dir.
            for target in (wt_file, default_wt_file):
                coord_deny = self._call(
                    app,
                    "guard.eval",
                    {
                        "tool_name": "write_file",
                        "tokens": [],
                        "args": {"TargetFile": target},
                        "context": {
                            "project_root": str(repo),
                            "state_dir": str(state_dir),
                            "is_coordinator": True,
                        },
                    },
                )
                self.assertEqual(coord_deny["decision"]["action"], "deny")
                self.assertIn("coordinator barrier", coord_deny["decision"]["reason"])

            # Coordinator is blocked on mutating shell and git commands targeting worktrees_dir.
            cmd_deny = self._call(
                app,
                "guard.eval",
                {
                    "tool_name": "run_command",
                    "tokens": ["git", "-C", str(custom_wt / "wt-1"), "commit", "-m", "msg"],
                    "args": None,
                    "context": {
                        "project_root": str(repo),
                        "state_dir": str(state_dir),
                        "is_coordinator": True,
                    },
                },
            )
            self.assertEqual(cmd_deny["decision"]["action"], "deny")

            # Coordinator with relative path inside cwd worktree is also blocked.
            rel_deny = self._call(
                app,
                "guard.eval",
                {
                    "tool_name": "edit_file",
                    "tokens": [],
                    "args": {"Path": "notes.txt"},
                    "context": {
                        "project_root": str(repo),
                        "state_dir": str(state_dir),
                        "cwd": str(custom_wt / "wt-1"),
                        "is_coordinator": True,
                    },
                },
            )
            self.assertEqual(rel_deny["decision"]["action"], "deny")

            # Coordinator may read inside worktrees_dir.
            read_ok = self._call(
                app,
                "guard.eval",
                {
                    "tool_name": "read_file",
                    "tokens": [],
                    "args": {"AbsolutePath": wt_file},
                    "context": {
                        "project_root": str(repo),
                        "state_dir": str(state_dir),
                        "is_coordinator": True,
                    },
                },
            )
            self.assertIsNone(read_ok["decision"])

    def test_guard_eval_relative_context_worktrees_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            repo.mkdir()
            self._init_repo(repo)
            state_dir = tmp_path / "state"

            app = LocalWorktreeApp()
            self._call(
                app,
                "initialize",
                {
                    "app": "local-worktree",
                    "config": {
                        "repo": "acme/demo",
                        "default_branch": "main",
                        "project_root": str(repo),
                        "options": {},
                    },
                    "env": {"state_dir": str(state_dir)},
                },
            )
            wt_target = str(repo / ".wt" / "acme__demo" / "wt-1" / "app.py")

            worker_ok = self._call(
                app,
                "guard.eval",
                {
                    "tool_name": "write_file",
                    "tokens": [],
                    "args": {"TargetFile": wt_target},
                    "context": {
                        "project_root": str(repo),
                        "worktrees_dir": ".wt",
                        "is_coordinator": False,
                    },
                },
            )
            self.assertIsNone(worker_ok["decision"])

            for ctx_root in (str(repo), ""):
                coord_deny = self._call(
                    app,
                    "guard.eval",
                    {
                        "tool_name": "write_file",
                        "tokens": [],
                        "args": {"TargetFile": wt_target},
                        "context": {
                            "project_root": ctx_root,
                            "worktrees_dir": ".wt",
                            "is_coordinator": True,
                        },
                    },
                )
                self.assertEqual(coord_deny["decision"]["action"], "deny")
                self.assertEqual(coord_deny["decision"]["reason"], "coordinator barrier")

    def test_guard_eval_attached_redirection_target(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            repo.mkdir()
            self._init_repo(repo)
            state_dir = tmp_path / "state"

            app = LocalWorktreeApp()
            self._call(
                app,
                "initialize",
                {
                    "app": "local-worktree",
                    "config": {
                        "repo": "acme/demo",
                        "default_branch": "main",
                        "project_root": str(repo),
                        "options": {"worktrees_dir": ".wt"},
                    },
                    "env": {"state_dir": str(state_dir)},
                },
            )
            for op in (">", ">>", "2>>", "&>"):
                res = self._call(
                    app,
                    "guard.eval",
                    {
                        "tool_name": "run_command",
                        "tokens": ["echo", "x", f"{op}{repo / 'hello.txt'}"],
                        "args": None,
                        "context": {
                            "project_root": str(repo),
                            "state_dir": str(state_dir),
                            "cwd": str(repo / ".wt" / "wt-1"),
                            "is_coordinator": False,
                        },
                    },
                )
                self.assertEqual(res["decision"]["action"], "deny", op)

    def test_no_handbook_references(self) -> None:
        src = (_APP_DIR / "local_worktree.py").read_text(encoding="utf-8")
        self.assertNotIn("." + "handbook", src)
        manifest = (_APP_DIR / "app.json").read_text(encoding="utf-8")
        self.assertNotIn("dev-" + "slots", manifest)

    def test_writable_roots_default_and_custom_worktrees_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            repo.mkdir()
            self._init_repo(repo)
            state_dir = tmp_path / "state"

            app_default = LocalWorktreeApp()
            self._call(
                app_default,
                "initialize",
                {
                    "app": "local-worktree",
                    "config": {"repo": "acme/demo", "project_root": str(repo), "options": {}},
                    "env": {"state_dir": str(state_dir)},
                },
            )
            self.assertEqual(
                self._call(app_default, "workspace.writable_roots", {"project_root": str(repo)}),
                {"writable_roots": [str((state_dir / "worktrees").resolve(False))]},
            )

            app_rel = LocalWorktreeApp()
            self._call(
                app_rel,
                "initialize",
                {
                    "app": "local-worktree",
                    "config": {"repo": "acme/demo", "options": {"worktrees_dir": ".wt"}},
                    "env": {"state_dir": str(state_dir)},
                },
            )
            self.assertEqual(
                self._call(app_rel, "workspace.writable_roots", {"project_root": str(repo)}),
                {"writable_roots": [str((repo / ".wt").resolve(False))]},
            )

            abs_wt = tmp_path / "custom-wt"
            app_abs = LocalWorktreeApp()
            self._call(
                app_abs,
                "initialize",
                {
                    "app": "local-worktree",
                    "config": {"repo": "acme/demo", "options": {"worktrees_dir": str(abs_wt)}},
                    "env": {"state_dir": str(state_dir)},
                },
            )
            self.assertEqual(
                self._call(app_abs, "workspace.writable_roots", {"project_root": str(repo)}),
                {"writable_roots": [str(abs_wt.resolve(False))]},
            )


if __name__ == "__main__":
    unittest.main()
