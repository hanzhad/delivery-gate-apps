"""Tests for the test-writer app."""

from __future__ import annotations

import json
import subprocess
import sys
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


if __name__ == "__main__":
    unittest.main()
