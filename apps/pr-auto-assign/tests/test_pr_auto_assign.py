"""Tests for the pr-auto-assign hook app."""

from __future__ import annotations

import hashlib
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

from pr_auto_assign import PrAutoAssignApp  # noqa: E402
from shared.dg_proto import StdioApp  # noqa: E402

ENTRY = _APP_DIR / "pr_auto_assign.py"


def _run_interactive(
    frames: list[dict[str, Any]],
    host_handler: Callable[[str, dict[str, Any]], dict[str, Any]] | None = None,
    *,
    init_params: dict[str, Any] | None = None,
) -> tuple[dict[str, Any], list[dict[str, Any]], list[tuple[str, dict[str, Any]]]]:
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
        responses: list[dict[str, Any]] = []
        try:
            proc.stdin.write(
                json.dumps({"api_version": 1, "id": 1, "method": "initialize", "params": init_params or {"app": "pr-auto-assign"}})
                + "\n"
            )
            proc.stdin.flush()
            init_resp = json.loads(proc.stdout.readline())
            assert init_resp["ok"] is True

            for idx, req in enumerate(frames, 2):
                frame = {"api_version": 1, "id": idx, **req}
                proc.stdin.write(json.dumps(frame) + "\n")
                proc.stdin.flush()
                while True:
                    raw = proc.stdout.readline()
                    if not raw:
                        raise AssertionError(f"EOF waiting for response; stderr={proc.stderr.read()!r}")
                    msg = json.loads(raw)
                    if "method" in msg:
                        cb_method = str(msg["method"])
                        cb_params = dict(msg.get("params") or {})
                        callbacks.append((cb_method, cb_params))
                        reply = (
                            host_handler(cb_method, cb_params)
                            if host_handler is not None
                            else {"ok": False, "error": {"code": "UNEXPECTED", "message": cb_method}}
                        )
                        proc.stdin.write(json.dumps({"api_version": 1, "id": msg["id"], **reply}) + "\n")
                        proc.stdin.flush()
                    elif msg.get("id") == idx:
                        responses.append(msg)
                        break

            shut_id = len(frames) + 2
            proc.stdin.write(json.dumps({"api_version": 1, "id": shut_id, "method": "shutdown", "params": {}}) + "\n")
            proc.stdin.flush()
            shut_resp = json.loads(proc.stdout.readline())
            assert shut_resp["ok"] is True
            assert proc.wait(timeout=10) == 0
            return init_resp, responses, callbacks
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)


class PrAutoAssignAppTests(unittest.TestCase):
    def test_uses_stdio_app_version_and_clean_manifest_env(self) -> None:
        self.assertTrue(issubclass(PrAutoAssignApp, StdioApp))
        self.assertEqual(PrAutoAssignApp.version, "0.3.0")

        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertRegex(manifest.get("version"), r"^\d+\.\d+\.\d+")
        env_keys = {str(x).upper() for x in (manifest.get("env_allowlist") or [])}
        env_pfxs = {str(x).upper() for x in (manifest.get("env_prefixes") or [])}
        self.assertFalse({"GH_TOKEN", "GITHUB_TOKEN"} & env_keys)
        self.assertFalse(any(p.startswith("GH_") for p in env_pfxs))
        self.assertEqual(manifest.get("env_allowlist"), [])
        self.assertEqual(manifest.get("env_prefixes"), [])

    def test_initialize_describe_and_shutdown(self) -> None:
        init_resp, resps, cbs = _run_interactive([{"method": "action.describe", "params": {}}])
        self.assertEqual(cbs, [])
        self.assertEqual(init_resp["result"]["name"], "pr-auto-assign")
        self.assertEqual(init_resp["result"]["version"], "0.3.0")
        self.assertEqual(init_resp["result"]["provides"], ["hooks"])
        assign_meta = resps[0]["result"]["actions"]["assign"]
        self.assertFalse(assign_meta["read_only"])
        self.assertTrue(assign_meta["mutating"])

    def test_assign_calls_host_forge_assign_and_merges_options(self) -> None:
        def ok_host(method: str, _params: dict[str, Any]) -> dict[str, Any]:
            self.assertEqual(method, "host.forge_assign")
            return {"ok": True, "result": {"assigned": True}}

        _, resps, cbs = _run_interactive(
            [
                {
                    "method": "action.run",
                    "params": {
                        "action": "assign",
                        "event": {"repo": "acme/demo", "pr_number": 42, "read_only": False},
                    },
                },
                {
                    "method": "action.run",
                    "params": {
                        "action": "assign",
                        "event": {
                            "repo": "acme/demo",
                            "pr_number": 42,
                            "options": {"assignees": ["bob"]},
                        },
                    },
                },
                {
                    "method": "action.run",
                    "params": {
                        "action": "assign",
                        "event": {
                            "repo": "acme/demo",
                            "pr_number": 42,
                            "options": {"assignees": ["bob"]},
                        },
                        "options": {"assignees": ["carol", " dave "]},
                    },
                },
            ],
            ok_host,
            init_params={"app": "pr-auto-assign", "config": {"options": {"assignees": ["alice"]}}},
        )
        self.assertTrue(all(r["ok"] for r in resps), resps)
        for r in resps:
            self.assertEqual(r["result"], {"decision": "continue", "reason": "assigned", "verdict": None})
        self.assertEqual(
            cbs,
            [
                ("host.forge_assign", {"repo": "acme/demo", "pr_number": 42, "assignees": ["alice"]}),
                ("host.forge_assign", {"repo": "acme/demo", "pr_number": 42, "assignees": ["bob"]}),
                ("host.forge_assign", {"repo": "acme/demo", "pr_number": 42, "assignees": ["carol", "dave"]}),
            ],
        )

    def test_assign_skips_when_read_only_or_missing_inputs(self) -> None:
        cases = [
            {"repo": "acme/demo", "pr_number": 1, "read_only": True, "options": {"assignees": ["alice"]}},
            {"repo": "acme/demo", "pr_number": 1, "options": {}},
            {"repo": "acme/demo", "pr_number": 1, "options": {"assignees": ["", "   "]}},
            {"repo": "", "pr_number": 1, "options": {"assignees": ["alice"]}},
            {"repo": "acme/demo", "pr_number": None, "options": {"assignees": ["alice"]}},
            {"repo": "acme/demo", "pr_number": True, "options": {"assignees": ["alice"]}},
            {"repo": "acme/demo", "pr_number": " ", "options": {"assignees": ["alice"]}},
        ]
        frames = [{"method": "action.run", "params": {"action": "assign", "event": ev}} for ev in cases]
        _, resps, cbs = _run_interactive(frames)
        self.assertEqual(cbs, [])
        for r in resps:
            self.assertTrue(r["ok"], r)
            self.assertEqual(r["result"], {"decision": "continue", "reason": "skipped", "verdict": None})

    def test_assign_host_error_tightens_blocked_infra(self) -> None:
        _, resps, _ = _run_interactive(
            [
                {
                    "method": "action.run",
                    "params": {
                        "action": "assign",
                        "event": {"repo": "acme/demo", "pr_number": 7, "options": {"assignees": ["alice"]}},
                    },
                }
            ],
            lambda _m, _p: {"ok": False, "error": {"code": "BLOCKED_INFRA", "message": "gh auth required"}},
        )
        res = resps[0]["result"]
        self.assertEqual(res["decision"], "tighten")
        self.assertIn("gh auth required", res["reason"])
        self.assertEqual(res["verdict"]["exit_code"], 7)
        self.assertEqual(res["verdict"]["status"], "BLOCKED_INFRA")
        self.assertFalse(res["verdict"]["allow_admin"])

    def test_unknown_action_and_lf_newlines(self) -> None:
        app = PrAutoAssignApp()
        resp, _ = app.handle_frame(
            {"api_version": 1, "id": 1, "method": "action.run", "params": {"action": "other", "event": {}}}
        )
        self.assertFalse(resp["ok"])
        self.assertEqual(resp["error"]["code"], "UNKNOWN_ACTION")

        script_bytes = (_APP_DIR / "pr_auto_assign.py").read_bytes()
        self.assertNotIn(b"\r\n", script_bytes)
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        if "files" in manifest and "pr_auto_assign.py" in manifest["files"]:
            self.assertEqual(
                manifest["files"]["pr_auto_assign.py"],
                hashlib.sha256(script_bytes).hexdigest(),
            )


if __name__ == "__main__":
    unittest.main()
