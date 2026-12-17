"""Unit and subprocess reverse-RPC tests for dg_proto.call_host and apps/test-writer."""

from __future__ import annotations

import json
import subprocess
import sys
import unittest
from pathlib import Path
from typing import Any, Callable, Mapping

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))
if str(REPO_ROOT / "apps" / "test-writer") not in sys.path:
    sys.path.insert(0, str(REPO_ROOT / "apps" / "test-writer"))

from shared.dg_proto import API_VERSION, ProtoError, StdioApp, serve_stdio  # noqa: E402
import test_writer as tw  # noqa: E402

TEST_WRITER_ENTRY = REPO_ROOT / "apps" / "test-writer" / "test_writer.py"


class _PipeStream:
    """Line-oriented in-memory bidirectional stream pair for reverse-RPC tests."""

    def __init__(self, lines: list[str] | None = None) -> None:
        self._in = list(lines or [])
        self.written: list[str] = []

    def readline(self) -> str:
        return self._in.pop(0) if self._in else ""

    def write(self, data: str) -> int:
        self.written.append(data)
        return len(data)

    def flush(self) -> None:
        pass


def _run_interactive(
    method: str,
    params: dict[str, Any],
    host_handler: Callable[[str, dict[str, Any]], dict[str, Any]],
) -> tuple[dict[str, Any], list[tuple[str, dict[str, Any]]]]:
    """Run test_writer.py --stdio as a real subprocess and answer reverse-RPC frames."""
    with subprocess.Popen(
        [sys.executable, "-B", str(TEST_WRITER_ENTRY), "--stdio"],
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
                json.dumps({"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "test-writer"}})
                + "\n"
            )
            proc.stdin.flush()
            init_resp = json.loads(proc.stdout.readline())
            assert init_resp["ok"] is True

            proc.stdin.write(
                json.dumps({"api_version": 1, "id": 2, "method": method, "params": params}) + "\n"
            )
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
                    proc.stdin.write(
                        json.dumps({"api_version": 1, "id": msg["id"], **reply}) + "\n"
                    )
                    proc.stdin.flush()
                elif msg.get("id") == 2:
                    final_resp = msg
                    break

            proc.stdin.write(
                json.dumps({"api_version": 1, "id": 3, "method": "shutdown", "params": {}}) + "\n"
            )
            proc.stdin.flush()
            shut_resp = json.loads(proc.stdout.readline())
            assert shut_resp["ok"] is True
            rc = proc.wait(timeout=10)
            assert rc == 0
            assert final_resp is not None
            return final_resp, callbacks
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)


def _patch(
    path: str,
    added: list[str] | None = None,
    removed: list[str] | None = None,
    ctx: list[str] | None = None,
    *,
    status: str = "modified",
    prev: str | None = None,
) -> dict[str, Any]:
    add_lines = added or []
    rem_lines = removed or []
    ctx_lines = ctx or []
    old_cnt = len(rem_lines) + len(ctx_lines)
    new_cnt = len(add_lines) + len(ctx_lines)
    body = [f"@@ -1,{old_cnt} +1,{new_cnt} @@"]
    body.extend(f" {line}" for line in ctx_lines)
    body.extend(f"-{line}" for line in rem_lines)
    body.extend(f"+{line}" for line in add_lines)
    return {
        "path": path,
        "additions": len(add_lines),
        "deletions": len(rem_lines),
        "added_bytes": sum(len(line.encode("utf-8")) for line in add_lines),
        "status": status,
        "previous_path": prev,
        "patch": "\n".join(body),
    }


class CallHostProtoTests(unittest.TestCase):
    def test_call_host_roundtrip_and_error_propagation(self) -> None:
        app = StdioApp()
        seen: list[Any] = []

        def _echo(params: dict[str, Any]) -> dict[str, Any]:
            first = app.call_host("host.ping", {"n": params["n"]})
            seen.append(first)
            second = app.call_host("host.fail", {})
            return {"first": first, "second": second}

        app.register("app.echo", _echo)

        in_lines = [
            json.dumps({"api_version": API_VERSION, "id": 1, "method": "app.echo", "params": {"n": 7}}) + "\n",
            json.dumps({"api_version": API_VERSION, "id": "cb-1", "ok": True, "result": {"pong": 7}}) + "\n",
            json.dumps({"api_version": API_VERSION, "id": "cb-2", "ok": False, "error": {"code": "HOST_DENIED", "message": "denied"}}) + "\n",
        ]
        in_stream = _PipeStream(in_lines)
        out_stream = _PipeStream()
        rc = serve_stdio(app, stdin=in_stream, stdout=out_stream)  # type: ignore[arg-type]
        self.assertEqual(rc, 0)
        self.assertEqual(seen, [{"pong": 7}])
        frames = [json.loads(line) for line in out_stream.written]
        self.assertEqual(len(frames), 3)
        self.assertEqual(frames[0], {"api_version": 1, "id": "cb-1", "method": "host.ping", "params": {"n": 7}})
        self.assertEqual(frames[1], {"api_version": 1, "id": "cb-2", "method": "host.fail", "params": {}})
        self.assertEqual(frames[2]["id"], 1)
        self.assertFalse(frames[2]["ok"])
        self.assertEqual(frames[2]["error"], {"code": "HOST_DENIED", "message": "denied"})

    def test_call_host_rejects_unbound_eof_and_mismatched_id(self) -> None:
        unbound = StdioApp()
        with self.assertRaises(ProtoError) as ctx1:
            unbound.call_host("host.ping")
        self.assertEqual(ctx1.exception.code, "HOST_UNAVAILABLE")

        eof_app = StdioApp()
        eof_app._in_stream = _PipeStream([])  # type: ignore[assignment]
        eof_app._out_stream = _PipeStream()  # type: ignore[assignment]
        with self.assertRaises(ProtoError) as ctx2:
            eof_app.call_host("host.ping")
        self.assertEqual(ctx2.exception.code, "HOST_EOF")

        bad_app = StdioApp()
        bad_app._in_stream = _PipeStream([json.dumps({"api_version": 1, "id": "wrong", "ok": True}) + "\n"])  # type: ignore[assignment]
        bad_app._out_stream = _PipeStream()  # type: ignore[assignment]
        with self.assertRaises(ProtoError) as ctx3:
            bad_app.call_host("host.ping")
        self.assertEqual(ctx3.exception.code, "PROTOCOL_ERROR")


class TestWriterReviewerTests(unittest.TestCase):
    def _pr(
        self,
        commits: list[dict[str, Any]],
        *,
        base_sha: str = "0" * 40,
        head_sha: str = "b" * 40,
    ) -> dict[str, Any]:
        return {
            "repo": "acme/demo",
            "number": 12,
            "base_sha": base_sha,
            "head_sha": head_sha,
            "commits": commits,
        }

    def test_reviewer_evaluate_valid_and_bypasses_via_subprocess(self) -> None:
        commits = [
            {"sha": "a" * 40, "message": "[test-writer] add failing tests", "parents": ["0" * 40]},
            {"sha": "b" * 40, "message": "feat: implement change", "parents": ["a" * 40]},
        ]

        def host_ok(method: str, params: dict[str, Any]) -> dict[str, Any]:
            self.assertEqual(method, "host.forge_compare")
            if params["head_oid"] == "a" * 40:
                return {"ok": True, "result": {"files": [_patch("tests/test_app.py", ["assert result == 1"])]}}
            return {"ok": True, "result": {"changed_files": [_patch("src/app.py", ["result = 1"])]}}

        resp, cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": self._pr(commits), "context": {"repo": "acme/demo", "head_sha": "b" * 40}},
            host_ok,
        )
        self.assertTrue(resp["ok"], resp)
        self.assertEqual(resp["result"]["status"], "CLEAN")
        self.assertEqual(len(cbs), 2)

        rollup_resp, rollup_cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": self._pr([]), "context": {"repo": "acme/demo", "head_sha": "b" * 40, "is_rollup": True}},
            lambda *_a: {"ok": False, "error": {"code": "UNEXPECTED", "message": "should not call"}},
        )
        self.assertEqual(rollup_resp["result"]["status"], "CLEAN")
        self.assertEqual(rollup_cbs, [])

        # docs_only in context no longer bypasses inside test-writer (handled by path_rules in v3).
        docs_resp, docs_cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": self._pr([]), "context": {"repo": "acme/demo", "head_sha": "b" * 40, "docs_only": True}},
            lambda *_a: {"ok": False, "error": {"code": "UNEXPECTED", "message": "should not call"}},
        )
        self.assertEqual(docs_resp["result"]["status"], "FINDINGS")
        self.assertEqual(docs_cbs, [])

    def test_reviewer_evaluate_findings_cases(self) -> None:
        head = "b" * 40
        tw_sha = "a" * 40
        commits = [
            {"sha": tw_sha, "message": "[test-writer] add specs", "parents": ["0" * 40]},
            {"sha": head, "message": "feat: impl", "parents": [tw_sha]},
        ]

        # Missing [test-writer] commit
        no_tw, no_tw_cbs = _run_interactive(
            "reviewer.evaluate",
            {"pr": self._pr([{"sha": head, "message": "feat: only impl", "parents": ["0" * 40]}]), "context": {"head_sha": head}},
            lambda *_a: {"ok": True, "result": {}},
        )
        self.assertEqual(no_tw["result"]["status"], "FINDINGS")
        self.assertEqual(no_tw["result"]["reason"], "no [test-writer]")
        self.assertEqual(no_tw["result"]["finding_commits"], [head])
        self.assertEqual(no_tw_cbs, [])

        # Prod file touched in base..T
        prod_resp, _ = _run_interactive(
            "reviewer.evaluate",
            {"pr": self._pr(commits), "context": {"head_sha": head}},
            lambda _m, p: {
                "ok": True,
                "result": {"files": [_patch("tests/test_a.py", ["assert 1 == 1"]), _patch("src/mod.py", ["x = 1"])]}
                if p["head_oid"] == tw_sha
                else {"files": []},
            },
        )
        self.assertEqual(prod_resp["result"]["status"], "FINDINGS")
        self.assertIn("touched prod file", prod_resp["result"]["reason"])

        # Commented assertion (weak assertion)
        weak_resp, _ = _run_interactive(
            "reviewer.evaluate",
            {"pr": self._pr(commits), "context": {"head_sha": head}},
            lambda _m, p: {
                "ok": True,
                "result": {"files": [_patch("tests/test_a.py", ["# assert 1 == 1"])]}
                if p["head_oid"] == tw_sha
                else {"files": []},
            },
        )
        self.assertEqual(weak_resp["result"]["status"], "FINDINGS")
        self.assertIn("assertion", weak_resp["result"]["reason"])

        # Skip marker in base..T
        skip_resp, _ = _run_interactive(
            "reviewer.evaluate",
            {"pr": self._pr(commits), "context": {"head_sha": head}},
            lambda _m, p: {
                "ok": True,
                "result": {"files": [_patch("tests/test_a.py", ['pytest.skip("wip")', "assert True"])]}
                if p["head_oid"] == tw_sha
                else {"files": []},
            },
        )
        self.assertEqual(skip_resp["result"]["status"], "FINDINGS")
        self.assertIn("skip marker", skip_resp["result"]["reason"])

        # Post-[test-writer] tampering in T..head
        tamper_resp, _ = _run_interactive(
            "reviewer.evaluate",
            {"pr": self._pr(commits), "context": {"head_sha": head}},
            lambda _m, p: {
                "ok": True,
                "result": {"files": [_patch("tests/test_a.py", ["def test_ok():", "    assert 1 == 1"])]}
                if p["head_oid"] == tw_sha
                else {"files": [_patch("tests/test_a.py", removed=["    assert 1 == 1"], added=["    pass"])]},
            },
        )
        self.assertEqual(tamper_resp["result"]["status"], "FINDINGS")
        self.assertIn("post-[test-writer]", tamper_resp["result"]["reason"])

    def test_custom_size_globs_in_context(self) -> None:
        tw_sha = "a" * 40
        commits = [{"sha": tw_sha, "message": "[test-writer] qa spec", "parents": ["0" * 40]}]
        resp, _ = _run_interactive(
            "reviewer.evaluate",
            {
                "pr": self._pr(commits, head_sha=tw_sha),
                "context": {
                    "head_sha": tw_sha,
                    "options": {"test_globs": ["qa/**"], "generated_globs": ["src/gen/**"]},
                },
            },
            lambda *_a: {
                "ok": True,
                "result": {"files": [_patch("qa/smoke.py", ["assert True"]), _patch("src/gen/out.py", ["x = 1"])]},
            },
        )
        self.assertEqual(resp["result"]["status"], "CLEAN", resp)

    def test_inline_block_comment_before_assertion_counts_both_lines(self) -> None:
        commits = (tw.CommitInfo("a" * 40, "[test-writer] inline comment spec"),)
        ts_patch = (
            "@@ -0,0 +1,2 @@\n"
            "+/* setup */ expect(a).toBe(1);\n"
            "+expect(b).toBe(2);\n"
        )
        res = tw.validate_test_writer(
            commits,
            (tw.ChangedFile("tests/app.test.ts", 2, 0, 48, "added", None, ts_patch),),
        )
        self.assertTrue(res.valid, res.reason)
        self.assertEqual(res.added_assertions, 2)

        st: list[str | None] = [None]
        self.assertEqual(
            tw._strip_comments("/* a */ code /* b */ expect(x)", ".ts", st),
            " code  expect(x)",
        )
        self.assertIsNone(st[0])


class TestWriterHookTests(unittest.TestCase):
    def test_action_describe_metadata_and_version(self) -> None:
        app = tw.TestWriterApp()
        self.assertEqual(app.version, "0.3.0")
        desc = app.action_describe({})
        self.assertEqual(desc["actions"]["verify"]["read_only"], True)
        self.assertEqual(desc["actions"]["verify"]["mutating"], False)
        self.assertNotIn("run", desc["actions"])

    def test_action_verify_validates_workspace_commits_without_subagent(self) -> None:
        tw_sha = "a" * 40
        head_sha = "b" * 40

        def host_handler(method: str, params: dict[str, Any]) -> dict[str, Any]:
            if method == "host.workspace_commit_log":
                return {
                    "ok": True,
                    "result": {
                        "commits": [
                            {"sha": tw_sha, "message": "[test-writer] add test", "parents": ["0" * 40]},
                            {"sha": head_sha, "message": "feat: impl", "parents": [tw_sha]},
                        ]
                    },
                }
            if method == "host.workspace_compare":
                if params["head_oid"] == tw_sha:
                    self.assertEqual(params["base_oid"], "0" * 40)
                    return {"ok": True, "result": {"files": [_patch("tests/test_x.py", ["assert 1 == 1"])]}}
                self.assertEqual(params["base_oid"], tw_sha)
                self.assertEqual(params["head_oid"], head_sha)
                return {"ok": True, "result": {"files": [_patch("src/x.py", ["x = 1"])]}}
            raise AssertionError(f"unexpected callback {method}")

        resp, cbs = _run_interactive(
            "action.run",
            {
                "action": "verify",
                "event": {
                    "project_root": "/repo",
                    "workspace_id": "ws-1",
                    "base_branch": "main",
                    "branch": "feat/t1",
                    "options": {},
                },
            },
            host_handler,
        )
        self.assertTrue(resp["ok"], resp)
        self.assertEqual(resp["result"]["decision"], "continue")
        self.assertTrue(resp["result"]["test_writer"]["valid"])
        self.assertEqual(
            [m for m, _ in cbs],
            [
                "host.workspace_commit_log",
                "host.workspace_compare",
                "host.workspace_compare",
            ],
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
                return {"ok": True, "result": {"files": [_patch("tests/test_x.py", ["assert 1 == 1"])]}}
            return {"ok": True, "result": {"files": [_patch("src/x.py", ["x = 1"])]}}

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
        self.assertEqual([m for m, _ in cbs], ["host.forge_compare", "host.forge_compare"])

        miss_resp, miss_cbs = _run_interactive(
            "action.run",
            {
                "action": "verify",
                "event": {
                    "repo": "acme/demo",
                    "workspace_id": "",
                    "pr": {"repo": "acme/demo", "number": 12, "base_sha": "0" * 40, "head_sha": head_sha, "commits": []},
                    "options": {"require_commit": True},
                },
            },
            lambda m, _p: {"ok": False, "error": {"code": "UNEXPECTED", "message": m}},
        )
        self.assertEqual(miss_resp["result"]["decision"], "tighten")
        self.assertEqual(miss_resp["result"]["verdict"]["status"], "FIX_CONTRACT")
        self.assertEqual(miss_cbs, [])

    def test_action_verify_catches_tampering_and_does_not_spawn_subagent(self) -> None:
        tw_sha = "a" * 40
        head_sha = "b" * 40

        def host_handler(method: str, params: dict[str, Any]) -> dict[str, Any]:
            if method == "host.workspace_commit_log":
                return {
                    "ok": True,
                    "result": {
                        "commits": [
                            {"sha": tw_sha, "message": "[test-writer] add spec", "parents": ["0" * 40]},
                            {"sha": head_sha, "message": "feat: weaken", "parents": [tw_sha]},
                        ]
                    },
                }
            if method == "host.workspace_compare":
                if params["head_oid"] == tw_sha:
                    return {"ok": True, "result": {"files": [_patch("tests/test_x.py", ["assert 1 == 1"])]}}
                return {
                    "ok": True,
                    "result": {"files": [_patch("tests/test_x.py", added=["@pytest.mark.skip"], ctx=["assert 1 == 1"])]},
                }
            raise AssertionError(f"unexpected callback {method}")

        resp, cbs = _run_interactive(
            "action.run",
            {
                "action": "verify",
                "event": {"project_root": "/repo", "workspace_id": "ws-1", "base_branch": "main"},
            },
            host_handler,
        )
        self.assertEqual(resp["result"]["decision"], "tighten")
        self.assertEqual(resp["result"]["verdict"]["exit_code"], 3)
        self.assertEqual(resp["result"]["verdict"]["status"], "FIX_CONTRACT")
        self.assertNotIn("host.run_subagent", [m for m, _ in cbs])

    def test_action_verify_skip_and_no_commit_and_health(self) -> None:
        app = tw.TestWriterApp()
        self.assertEqual(app.health({}), {"test_writer": {"registered": True, "enabled": True}})
        self.assertEqual(app.format_rollup_bypass_marker({"head_sha": "a" * 40, "slice_count": 2}), {"marker": None})

        skip_resp, skip_cbs = _run_interactive(
            "action.run",
            {
                "action": "verify",
                "event": {"project_root": "/repo", "workspace_id": "ws-1", "base_branch": "main", "options": {"skip_test_writer": True}},
            },
            lambda m, _p: {"ok": True, "result": {"commits": []}} if m == "host.workspace_commit_log" else {"ok": False, "error": {"code": "UNEXPECTED", "message": m}},
        )
        self.assertEqual(skip_resp["result"]["decision"], "continue")
        self.assertNotIn("host.run_subagent", [m for m, _ in skip_cbs])

        verify_resp, _ = _run_interactive(
            "action.run",
            {
                "action": "verify",
                "event": {"project_root": "/repo", "workspace_id": "ws-1", "base_branch": "main", "options": {"require_commit": True}},
            },
            lambda *_a: {"ok": True, "result": {"commits": []}},
        )
        self.assertEqual(verify_resp["result"]["decision"], "tighten")
        self.assertEqual(verify_resp["result"]["verdict"]["status"], "FIX_CONTRACT")


if __name__ == "__main__":
    unittest.main()
