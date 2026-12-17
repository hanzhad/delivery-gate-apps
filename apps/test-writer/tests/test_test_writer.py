"""Tests for the test-writer app."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any, Callable

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

import test_writer as tw  # noqa: E402

ENTRY = _APP_DIR / "test_writer.py"


def _run_interactive(
    method: str,
    params: dict[str, Any],
    host_handler: Callable[[str, dict[str, Any]], dict[str, Any]],
    *,
    init_params: dict[str, Any] | None = None,
) -> tuple[dict[str, Any], list[tuple[str, dict[str, Any]]]]:
    with subprocess.Popen(
        [sys.executable, "-B", str(ENTRY), "--stdio"],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        bufsize=1,
    ) as proc:
        assert proc.stdin is not None and proc.stdout is not None and proc.stderr is not None
        callbacks: list[tuple[str, dict[str, Any]]] = []
        try:
            proc.stdin.write(
                json.dumps({"api_version": 1, "id": 1, "method": "initialize", "params": init_params or {"app": "test-writer"}}) + "\n"
            )
            proc.stdin.flush()
            init_resp = json.loads(proc.stdout.readline())
            assert init_resp["ok"] is True

            proc.stdin.write(json.dumps({"api_version": 1, "id": 2, "method": method, "params": params}) + "\n")
            proc.stdin.flush()

            final_resp: dict[str, Any] | None = None
            while True:
                raw = proc.stdout.readline()
                if not raw:
                    raise AssertionError(f"EOF waiting for response; stderr={proc.stderr.read()!r}")
                msg = json.loads(raw)
                if "method" in msg:
                    cb_method = str(msg["method"])
                    cb_params = dict(msg.get("params") or {})
                    callbacks.append((cb_method, cb_params))
                    reply = host_handler(cb_method, cb_params)
                    proc.stdin.write(json.dumps({"api_version": 1, "id": msg["id"], **reply}) + "\n")
                    proc.stdin.flush()
                elif msg.get("id") == 2:
                    final_resp = msg
                    break

            proc.stdin.write(json.dumps({"api_version": 1, "id": 3, "method": "shutdown", "params": {}}) + "\n")
            proc.stdin.flush()
            shut_resp = json.loads(proc.stdout.readline())
            assert shut_resp["ok"] is True
            assert proc.wait(timeout=10) == 0
            assert final_resp is not None
            return final_resp, callbacks
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)


def _patch(path: str, added: list[str] | None = None, removed: list[str] | None = None) -> dict[str, Any]:
    add_lines = added or []
    rem_lines = removed or []
    body = [f"@@ -1,{len(rem_lines)} +1,{len(add_lines)} @@"]
    body.extend(f"-{line}" for line in rem_lines)
    body.extend(f"+{line}" for line in add_lines)
    return {
        "path": path,
        "additions": len(add_lines),
        "deletions": len(rem_lines),
        "added_bytes": sum(len(line.encode("utf-8")) for line in add_lines),
        "status": "modified",
        "previous_path": None,
        "patch": "\n".join(body),
    }


class TestWriterAppTests(unittest.TestCase):
    def test_reviewer_evaluate_uses_forge_compare_and_no_docs_only_bypass(self) -> None:
        tw_sha = "a" * 40
        head_sha = "b" * 40
        commits = [
            {"sha": tw_sha, "message": "[test-writer] add spec", "parents": ["0" * 40]},
            {"sha": head_sha, "message": "feat: impl", "parents": [tw_sha]},
        ]
        pr = {"repo": "acme/demo", "number": 12, "base_sha": "0" * 40, "head_sha": head_sha, "commits": commits}

        def host_ok(method: str, params: dict[str, Any]) -> dict[str, Any]:
            self.assertEqual(method, "host.forge_compare")
            if params["head_oid"] == tw_sha:
                return {"ok": True, "result": {"files": [_patch("qa/smoke.py", ["assert 1 == 1"]), _patch("src/gen/out.py", ["x = 1"])]}}
            return {"ok": True, "result": {"files": [_patch("src/app.py", ["y = 1"])]}}

        resp, cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": pr, "context": {"repo": "acme/demo", "head_sha": head_sha, "options": {"test_globs": ["qa/**"], "generated_globs": ["src/gen/**"]}}},
            host_ok,
        )
        self.assertEqual(resp["result"]["status"], "CLEAN", resp)
        self.assertEqual([m for m, _ in cbs], ["host.forge_compare", "host.forge_compare"])

        # docs_only in context no longer bypasses; missing [test-writer] returns FINDINGS.
        no_bypass, _ = _run_interactive(
            "reviewer.evaluate",
            {"pr": {**pr, "commits": [{"sha": head_sha, "message": "docs: x", "parents": ["0" * 40]}]}, "context": {"head_sha": head_sha, "docs_only": True}},
            lambda *_a: {"ok": True, "result": {}},
        )
        self.assertEqual(no_bypass["result"]["status"], "FINDINGS")

        # is_rollup still bypasses.
        rollup, rollup_cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": {**pr, "commits": []}, "context": {"head_sha": head_sha, "is_rollup": True}},
            lambda *_a: {"ok": True, "result": {}},
        )
        self.assertEqual(rollup["result"]["status"], "CLEAN")
        self.assertEqual(rollup_cbs, [])

    def test_action_run_and_verify_with_options_globs(self) -> None:
        tw_sha = "a" * 40

        def host_handler(method: str, params: dict[str, Any]) -> dict[str, Any]:
            if method == "host.workspace_commit_log":
                return {"ok": True, "result": {"commits": [{"sha": tw_sha, "message": "[test-writer] spec", "parents": ["0" * 40]}]}}
            if method == "host.workspace_compare":
                return {"ok": True, "result": {"files": [_patch("qa/test_spec.py", ["assert True"])]}}
            raise AssertionError(f"unexpected callback: {method} {params}")

        resp, _ = _run_interactive(
            "action.run",
            {"action": "verify", "event": {"project_root": "/repo", "workspace_id": "ws-1", "base_branch": "main", "options": {"test_globs": ["qa/**"]}}},
            host_handler,
        )
        self.assertEqual(resp["result"]["decision"], "continue")
        self.assertTrue(resp["result"]["test_writer"]["valid"])

        # docs_only option no longer bypasses missing [test-writer] commit.
        strict_resp, _ = _run_interactive(
            "action.run",
            {"action": "verify", "event": {"project_root": "/repo", "workspace_id": "ws-1", "base_branch": "main", "options": {"require_commit": True, "docs_only": True}}},
            lambda *_a: {"ok": True, "result": {"commits": []}},
        )
        self.assertEqual(strict_resp["result"]["decision"], "tighten")
        self.assertEqual(strict_resp["result"]["verdict"]["status"], "FIX_CONTRACT")

        app = tw.TestWriterApp()
        self.assertEqual(app.health({}), {"test_writer": {"registered": True, "enabled": True}})
        self.assertEqual(app.format_rollup_bypass_marker({"head_sha": tw_sha, "slice_count": 2}), {"marker": None})

    def test_manifest_and_version_030(self) -> None:
        self.assertEqual(tw.TestWriterApp.version, "0.3.0")
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertRegex(manifest.get("version"), r"^\d+\.\d+\.\d+")
        self.assertTrue(manifest.get("counts_toward_breaker"))
        self.assertEqual(
            manifest.get("migration"),
            {
                "legacy_role": "reviewer",
                "gate_keys": ["test_writer"],
                "flag_disables": {"docs_only": ["test-writer"]},
            },
        )
        prereqs = manifest.get("agent", {}).get("prerequisites") or []
        self.assertFalse(any("run_subagent" in str(p) for p in prereqs))
        hooks = manifest.get("agent", {}).get("config_example", {}).get("apps", {}).get("test-writer", {}).get("hooks", [])
        self.assertTrue(hooks)
        self.assertFalse(any(h.get("stage") == "implement" for h in hooks))
        self.assertTrue(all(h.get("action") == "verify" for h in hooks))
        self.assertTrue(
            any(
                (h.get("stage"), h.get("when")) in (("open_pr", "before"), ("gate_evaluate", "before"))
                for h in hooks
            )
        )

    def test_action_verify_empty_workspace_uses_pr_commits_and_forge_compare(self) -> None:
        tw_sha = "a" * 40
        head_sha = "b" * 40
        commits = [
            {"sha": tw_sha, "message": "[test-writer] spec", "parents": ["0" * 40]},
            {"sha": head_sha, "message": "feat: impl", "parents": [tw_sha]},
        ]

        def host_handler(method: str, params: dict[str, Any]) -> dict[str, Any]:
            self.assertEqual(method, "host.forge_compare")
            if params["head_oid"] == tw_sha:
                return {"ok": True, "result": {"files": [_patch("tests/test_spec.py", ["assert 1 == 1"])]}}
            return {"ok": True, "result": {"files": [_patch("src/app.py", ["x = 1"])]}}

        resp, cbs = _run_interactive(
            "action.run",
            {
                "action": "verify",
                "event": {
                    "repo": "acme/demo",
                    "workspace_id": "",
                    "pr": {"repo": "acme/demo", "number": 12, "base_sha": "0" * 40, "head_sha": head_sha, "commits": commits},
                    "options": {"require_commit": True},
                },
            },
            host_handler,
        )
        self.assertTrue(resp["ok"], resp)
        self.assertEqual(resp["result"]["decision"], "continue")
        self.assertTrue(resp["result"]["test_writer"]["valid"])
        self.assertEqual([m for m, _ in cbs], ["host.forge_compare", "host.forge_compare"])

    def test_evaluate_skip_test_writer_and_empty_base_sha(self) -> None:
        tw_sha = "a" * 40
        pr_no_tw = {"repo": "acme/demo", "number": 12, "base_sha": "0" * 40, "head_sha": tw_sha, "commits": []}

        skip_resp, skip_cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": pr_no_tw, "context": {"repo": "acme/demo", "head_sha": tw_sha, "options": {"skip_test_writer": True}}},
            lambda m, _p: {"ok": False, "error": {"code": "UNEXPECTED", "message": m}},
        )
        self.assertEqual(skip_resp["result"]["status"], "CLEAN")
        self.assertEqual(skip_cbs, [])

        init_skip_resp, init_skip_cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": pr_no_tw, "context": {"repo": "acme/demo", "head_sha": tw_sha}},
            lambda m, _p: {"ok": False, "error": {"code": "UNEXPECTED", "message": m}},
            init_params={"app": "test-writer", "config": {"options": {"skip_test_writer": True}}},
        )
        self.assertEqual(init_skip_resp["result"]["status"], "CLEAN")
        self.assertEqual(init_skip_cbs, [])

        orphan_pr = {
            "repo": "acme/demo",
            "number": 12,
            "base_sha": "",
            "head_sha": tw_sha,
            "commits": [{"sha": tw_sha, "message": "[test-writer] init", "parents": []}],
            "changed_files": [_patch("tests/test_init.py", ["assert 1 == 1"])],
        }

        def strict_host(method: str, params: dict[str, Any]) -> dict[str, Any]:
            if method == "host.forge_compare" and not params.get("base_oid"):
                return {"ok": False, "error": {"code": "INVALID_PARAMS", "message": "missing base_oid"}}
            return {"ok": True, "result": {"files": [_patch("tests/test_init.py", ["assert 1 == 1"])]}}

        orphan_resp, orphan_cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": orphan_pr, "context": {"repo": "acme/demo", "head_sha": tw_sha}},
            strict_host,
        )
        self.assertTrue(orphan_resp["ok"], orphan_resp)
        self.assertIn(orphan_resp["result"]["status"], ("CLEAN", "FINDINGS"))
        self.assertTrue(all(p.get("base_oid") for m, p in orphan_cbs if m == "host.forge_compare"))


class TestWriterGuardTests(unittest.TestCase):
    def _assert_allow(self, resp: dict[str, Any]) -> None:
        self.assertTrue(resp.get("ok"), resp)
        dec = resp["result"].get("decision")
        self.assertTrue(
            dec is None or (isinstance(dec, dict) and dec.get("action") == "allow"),
            resp,
        )

    def _assert_deny(self, resp: dict[str, Any], expected_substr: str = "") -> None:
        self.assertTrue(resp.get("ok"), resp)
        dec = resp["result"].get("decision")
        self.assertIsInstance(dec, dict, resp)
        self.assertEqual(dec.get("action"), "deny", resp)
        reason = str(dec.get("reason") or "")
        self.assertTrue(reason.strip(), resp)
        if expected_substr:
            self.assertIn(expected_substr.lower(), reason.lower(), resp)

    def _guard_eval(
        self,
        tool_name: str,
        *,
        tokens: list[str] | tuple[str, ...] = (),
        args: dict[str, Any] | None = None,
        context: dict[str, Any] | None = None,
        options: dict[str, Any] | None = None,
        host_handler: Callable[[str, dict[str, Any]], dict[str, Any]] | None = None,
        state_dir: Path | None = None,
        init_options: dict[str, Any] | None = None,
    ) -> tuple[dict[str, Any], list[tuple[str, dict[str, Any]]]]:
        ctx = dict(context or {})
        if state_dir is not None:
            ctx.setdefault("state_dir", str(state_dir))
        params: dict[str, Any] = {
            "tool_name": tool_name,
            "tokens": list(tokens),
            "args": args,
            "context": ctx,
        }
        if options is not None:
            params["options"] = dict(options)
        init_params: dict[str, Any] = {"app": "test-writer"}
        if state_dir is not None:
            init_params["env"] = {"state_dir": str(state_dir)}
        if init_options is not None:
            init_params["config"] = {"options": dict(init_options)}
        return _run_interactive(
            "guard.eval",
            params,
            host_handler or (lambda m, p: {"ok": False, "error": {"code": "UNEXPECTED", "message": f"{m}: {p}"}}),
            init_params=init_params,
        )

    def test_guard_manifest_and_initialize_provides(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest.get("kind"), "reviewer")
        self.assertEqual(manifest.get("provides"), ["reviewer", "hooks", "guard"])
        self.assertTrue(manifest.get("counts_toward_breaker"))

        weakening = manifest.get("option_weakening") or {}
        self.assertEqual(weakening.get("non_prod_globs"), "subset_of_base")
        self.assertEqual(weakening.get("skip_test_writer"), "true")

        props = manifest.get("agent", {}).get("options_schema", {}).get("properties", {})
        self.assertEqual(props.get("non_prod_globs", {}).get("type"), "array")
        self.assertEqual(props.get("non_prod_globs", {}).get("default"), [".github/**"])
        self.assertIn("skip_test_writer", props)
        self.assertIs(props["skip_test_writer"].get("default"), False)

        proc = subprocess.run(
            [sys.executable, "-B", str(ENTRY), "--stdio"],
            input=(
                json.dumps({"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "test-writer"}})
                + "\n"
                + json.dumps({"api_version": 1, "id": 2, "method": "shutdown", "params": {}})
                + "\n"
            ),
            capture_output=True,
            text=True,
            encoding="utf-8",
            timeout=10,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        resps = [json.loads(ln) for ln in proc.stdout.splitlines() if ln.strip()]
        self.assertEqual(len(resps), 2, resps)
        self.assertTrue(resps[0]["ok"], resps[0])
        self.assertEqual(resps[0]["result"].get("provides"), ["reviewer", "hooks", "guard"])

    def test_guard_blocks_prod_edits_until_commit_then_caches_by_workspace_and_branch(self) -> None:
        tw_sha = "c" * 40
        with tempfile.TemporaryDirectory() as tmp:
            sd = Path(tmp) / "state"
            base_ctx = {
                "project_root": "/repo",
                "workspace_id": "ws-1",
                "branch": "feat/37-demo",
                "session_id": "impl-1",
                "root_session_id": "root-1",
            }
            empty_log = lambda m, _p: (
                {"ok": True, "result": {"commits": []}}
                if m == "host.workspace_commit_log"
                else {"ok": False, "error": {"code": "UNEXPECTED", "message": m}}
            )

            for label, tool, toks, args in (
                ("slot_edit_args", "slot_edit", [], {"path": "src/app.py"}),
                ("slot_edit_tokens", "slot_edit", ["src/app.py"], None),
                ("slot_write_args", "slot_write", [], {"path": "src/app.py"}),
                ("slot_write_tokens", "slot_write", ["src/app.py"], None),
            ):
                with self.subTest(shape=label):
                    resp, cbs = self._guard_eval(
                        tool,
                        tokens=toks,
                        args=args,
                        context=base_ctx,
                        host_handler=empty_log,
                        state_dir=sd,
                    )
                    self._assert_deny(resp, "[test-writer]")
                    self.assertEqual([m for m, _ in cbs], ["host.workspace_commit_log"])

            # Confirm [test-writer] commit via host.workspace_commit_log and cache in state_dir.
            confirm_log = lambda m, _p: (
                {"ok": True, "result": {"commits": [{"sha": tw_sha, "message": "[test-writer] add spec", "parents": ["0" * 40]}]}}
                if m == "host.workspace_commit_log"
                else {"ok": False, "error": {"code": "UNEXPECTED", "message": m}}
            )
            ok_resp, ok_cbs = self._guard_eval(
                "slot_edit",
                args={"path": "src/app.py"},
                context=base_ctx,
                host_handler=confirm_log,
                state_dir=sd,
            )
            self._assert_allow(ok_resp)
            self.assertEqual([m for m, _ in ok_cbs], ["host.workspace_commit_log"])

            # Subsequent prod edits in another session use cached state_dir without re-querying.
            for tool, toks, args in (
                ("slot_edit", [], {"path": "src/other.py"}),
                ("slot_write", ["src/other.py"], None),
            ):
                cached_resp, cached_cbs = self._guard_eval(
                    tool,
                    tokens=toks,
                    args=args,
                    context={**base_ctx, "session_id": "impl-2"},
                    state_dir=sd,
                )
                self._assert_allow(cached_resp)
                self.assertEqual(cached_cbs, [])

            # Cache must be keyed by (workspace_id, branch), not shared across branches/workspaces.
            for diff_ctx in (
                {**base_ctx, "branch": "feat/37-other"},
                {**base_ctx, "workspace_id": "ws-2"},
            ):
                miss_resp, miss_cbs = self._guard_eval(
                    "slot_edit",
                    args={"path": "src/app.py"},
                    context=diff_ctx,
                    host_handler=empty_log,
                    state_dir=sd,
                )
                self._assert_deny(miss_resp, "[test-writer]")
                self.assertEqual([m for m, _ in miss_cbs], ["host.workspace_commit_log"])

    def test_guard_same_session_violation_and_safe_pre_tool_tracking(self) -> None:
        tw_sha = "d" * 40
        with tempfile.TemporaryDirectory() as tmp:
            sd = Path(tmp) / "state"
            scenarios = (
                (
                    "run_command",
                    "ws-rc",
                    "feat/37-rc",
                    "tw-sess-rc",
                    "impl-sess-rc",
                    "run_command",
                    ["git", "commit", "-m", "[test-writer] add tests"],
                    None,
                ),
                (
                    "slot_exec",
                    "ws-se",
                    "feat/37-se",
                    "tw-sess-se",
                    "impl-sess-se",
                    "slot_exec",
                    [],
                    {"slot_id": "ws-se", "command": ["git", "commit", "-m", "[test-writer] add tests"]},
                ),
            )
            for label, wid, br, tw_sid, impl_sid, cmd_tool, cmd_toks, cmd_args in scenarios:
                with self.subTest(tool=label):
                    root_sid = "coord-root-1"
                    # 1. PreToolUse on git commit records only test_writer_session_id, not commit confirmation.
                    commit_resp, commit_cbs = self._guard_eval(
                        cmd_tool,
                        tokens=cmd_toks,
                        args=cmd_args,
                        context={
                            "project_root": "/repo",
                            "workspace_id": wid,
                            "branch": br,
                            "session_id": tw_sid,
                            "root_session_id": root_sid,
                        },
                        state_dir=sd,
                    )
                    self._assert_allow(commit_resp)
                    self.assertEqual(commit_cbs, [])

                    # 2. If git commit failed (empty commit log), prod edit is still denied.
                    failed_commit_resp, _ = self._guard_eval(
                        "slot_edit",
                        args={"path": "src/app.py"},
                        context={
                            "project_root": "/repo",
                            "workspace_id": wid,
                            "branch": br,
                            "session_id": impl_sid,
                            "root_session_id": root_sid,
                        },
                        host_handler=lambda m, _p: {"ok": True, "result": {"commits": []}},
                        state_dir=sd,
                    )
                    self._assert_deny(failed_commit_resp, "[test-writer]")

                    # 3. Once commit exists, same session is denied, sibling under same root_session_id is allowed.
                    confirm_log = lambda m, _p: (
                        {"ok": True, "result": {"commits": [{"sha": tw_sha, "message": "[test-writer] add tests", "parents": ["0" * 40]}]}}
                        if m == "host.workspace_commit_log"
                        else {"ok": False, "error": {"code": "UNEXPECTED", "message": m}}
                    )
                    same_sess_resp, _ = self._guard_eval(
                        "slot_edit",
                        args={"path": "src/app.py"},
                        context={
                            "project_root": "/repo",
                            "workspace_id": wid,
                            "branch": br,
                            "session_id": tw_sid,
                            "root_session_id": root_sid,
                        },
                        host_handler=confirm_log,
                        state_dir=sd,
                    )
                    self._assert_deny(same_sess_resp, "session")

                    sibling_resp, _ = self._guard_eval(
                        "slot_write",
                        args={"path": "src/app.py"},
                        context={
                            "project_root": "/repo",
                            "workspace_id": wid,
                            "branch": br,
                            "session_id": impl_sid,
                            "root_session_id": root_sid,
                        },
                        host_handler=confirm_log,
                        state_dir=sd,
                    )
                    self._assert_allow(sibling_resp)

    def test_guard_non_prod_globs_allow_before_commit_and_in_test_writer_session(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sd = Path(tmp) / "state"
            tw_ctx = {
                "project_root": "/repo",
                "workspace_id": "ws-np",
                "branch": "feat/37-np",
                "session_id": "tw-sess-np",
                "root_session_id": "root-np",
            }
            # Record test_writer_session_id with zero [test-writer] commits in git log.
            pre_resp, _ = self._guard_eval(
                "run_command",
                tokens=["git", "commit", "-m", "[test-writer] tests"],
                context=tw_ctx,
                state_dir=sd,
            )
            self._assert_allow(pre_resp)

            empty_log = lambda m, _p: {"ok": True, "result": {"commits": []}}
            for path in (
                ".github/workflows/ci.yml",
                "tests/test_a.py",
                "docs/guide.md",
                "fixtures/sample.json",
            ):
                with self.subTest(default_non_prod=path):
                    resp, _ = self._guard_eval(
                        "slot_edit",
                        args={"path": path},
                        context=tw_ctx,
                        host_handler=empty_log,
                        state_dir=sd,
                    )
                    self._assert_allow(resp)

            # By default, config.yaml is treated as prod and denied before commit.
            yaml_default_resp, _ = self._guard_eval(
                "slot_edit",
                args={"path": "config.yaml"},
                context=tw_ctx,
                host_handler=empty_log,
                state_dir=sd,
            )
            self._assert_deny(yaml_default_resp)

            # With custom non_prod_globs, config.yaml and .github/** are allowed even in test_writer_session_id.
            custom_globs = ["*.yaml", "*.yml", ".github/**"]
            for mode in ("call_options", "init_options"):
                for path in ("config.yaml", ".github/workflows/ci.yml"):
                    with self.subTest(mode=mode, path=path):
                        resp, _ = self._guard_eval(
                            "slot_write",
                            args={"path": path},
                            context=tw_ctx,
                            options={"non_prod_globs": custom_globs} if mode == "call_options" else None,
                            init_options={"non_prod_globs": custom_globs} if mode == "init_options" else None,
                            host_handler=empty_log,
                            state_dir=sd,
                        )
                        self._assert_allow(resp)

                prod_resp, _ = self._guard_eval(
                    "slot_edit",
                    args={"path": "src/app.py"},
                    context=tw_ctx,
                    options={"non_prod_globs": custom_globs} if mode == "call_options" else None,
                    init_options={"non_prod_globs": custom_globs} if mode == "init_options" else None,
                    host_handler=empty_log,
                    state_dir=sd,
                )
                self._assert_deny(prod_resp)

    def test_guard_skip_test_writer_hotfix_bypass(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sd = Path(tmp) / "state"
            ctx = {
                "project_root": "/repo",
                "workspace_id": "ws-hotfix",
                "branch": "hotfix/37-urgent",
                "session_id": "hotfix-sess",
                "root_session_id": "root-hotfix",
            }
            empty_log = lambda m, _p: {"ok": True, "result": {"commits": []}}

            call_resp, _ = self._guard_eval(
                "slot_edit",
                args={"path": "src/app.py"},
                context=ctx,
                options={"skip_test_writer": True},
                host_handler=empty_log,
                state_dir=sd,
            )
            self._assert_allow(call_resp)

            init_resp, _ = self._guard_eval(
                "slot_write",
                tokens=["src/app.py"],
                args=None,
                context=ctx,
                init_options={"skip_test_writer": True},
                host_handler=empty_log,
                state_dir=sd,
            )
            self._assert_allow(init_resp)


if __name__ == "__main__":
    unittest.main()
