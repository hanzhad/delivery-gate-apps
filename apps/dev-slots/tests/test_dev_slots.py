"""Tests for the dev-slots app."""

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

from dev_slots import DevSlotsApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class DevSlotsAppTests(unittest.TestCase):
    def test_zero_core_or_adapters_imports(self) -> None:
        src = (_APP_DIR / "dev_slots.py").read_text(encoding="utf-8")
        self.assertNotIn("from core", src)
        self.assertNotIn("import core", src)
        self.assertNotIn("from adapters", src)
        self.assertNotIn("import adapters", src)

    def test_acquire_token_storage_exec_and_guard(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = Path(tmp) / "state"
            seen_cmds: list[list[str]] = []
            tok = "a" * 64

            def fake_runner(cmd, **kwargs):
                seen_cmds.append(list(cmd))
                if "acquire" in cmd:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({
                            "ok": True,
                            "slot_id": "slot-1234",
                            "holder": "sess-1",
                            "branch": "feat/demo",
                            "state": "active",
                            "lease_token": tok,
                        }),
                        "",
                    )
                if "exec" in cmd:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({"exit_code": 0, "stdout": f"ok {tok}", "stderr": ""}),
                        "",
                    )
                if "release" in cmd:
                    return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True}), "")
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"slots": []}), "")

            app = DevSlotsApp(runner=fake_runner)
            frames = [
                {
                    "api_version": 1,
                    "id": 1,
                    "method": "initialize",
                    "params": {
                        "app": "agent-devcontainers",
                        "config": {"options": {"transport": "docker"}},
                        "env": {"state_dir": str(state_dir)},
                    },
                },
                {
                    "api_version": 1,
                    "id": 2,
                    "method": "workspace.acquire",
                    "params": {"project_root": "/projects/demo", "holder": "sess-1", "session_id": "sess-1"},
                },
                {
                    "api_version": 1,
                    "id": 3,
                    "method": "workspace.exec",
                    "params": {"project_root": "/projects/demo", "workspace_id": "slot-1234", "command": ["echo", "hi"]},
                },
                {
                    "api_version": 1,
                    "id": 4,
                    "method": "guard.eval",
                    "params": {
                        "tool_name": "run_command",
                        "tokens": ["devcontainer-orchestrator", "operator", "acquire", "--project", "/projects/demo"],
                        "context": {"root_session_id": "sess-1", "state_dir": str(state_dir)},
                    },
                },
                {
                    "api_version": 1,
                    "id": 5,
                    "method": "guard.eval",
                    "params": {
                        "tool_name": "read_file",
                        "tokens": [],
                        "args": {"TargetFile": str(state_dir / "agent-devcontainers-tokens" / "slot-1234.token")},
                        "context": {"root_session_id": "sess-1", "state_dir": str(state_dir)},
                    },
                },
                {
                    "api_version": 1,
                    "id": 6,
                    "method": "workspace.release",
                    "params": {"project_root": "/projects/demo", "workspace_id": "slot-1234", "holder": "sess-1", "discard": True},
                },
                {"api_version": 1, "id": 7, "method": "shutdown", "params": {}},
            ]
            stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
            stdout = io.StringIO()
            self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
            resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
            self.assertTrue(all(r["ok"] for r in resps), resps)
            self.assertNotIn("lease_token", resps[1]["result"])
            self.assertEqual(resps[2]["result"]["stdout"], "ok [REDACTED]")
            self.assertEqual(resps[3]["result"]["decision"]["action"], "rewrite")
            self.assertIn("--session sess-1", resps[3]["result"]["decision"]["rewritten_command"])
            self.assertEqual(resps[4]["result"]["decision"]["action"], "deny")
            self.assertFalse((state_dir / "agent-devcontainers-tokens" / "slot-1234.token").exists())


if __name__ == "__main__":
    unittest.main()
