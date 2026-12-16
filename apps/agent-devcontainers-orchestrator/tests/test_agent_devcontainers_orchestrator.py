"""Tests for the agent-devcontainers-orchestrator app."""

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

from agent_devcontainers_orchestrator import AgentDevcontainersOrchestratorApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class AgentDevcontainersOrchestratorAppTests(unittest.TestCase):
    def test_zero_core_or_adapters_imports(self) -> None:
        src = (_APP_DIR / "agent_devcontainers_orchestrator.py").read_text(encoding="utf-8")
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

            app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
            frames = [
                {
                    "api_version": 1,
                    "id": 1,
                    "method": "initialize",
                    "params": {
                        "app": "agent-devcontainers-orchestrator",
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

    def test_guard_mcp_session_binding_coordinator_secrets_and_allowed_paths(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = Path(tmp) / "state"
            app = AgentDevcontainersOrchestratorApp()
            app.on_initialize({
                "app": "agent-devcontainers-orchestrator",
                "config": {"options": {"transport": "docker"}},
                "env": {"state_dir": str(state_dir)},
            })

            # 1. MCP session binding: rewrite when unset, deny when foreign/missing, allow when matching.
            for tool in ("acquire", "resume", "slot_acquire", "slot_resume"):
                rw = app.guard_eval({
                    "tool_name": f"mcp_agent-devcontainers-orchestrator-mcp_{tool}",
                    "tokens": [],
                    "args": {"project": "/projects/demo", "holder": ""},
                    "context": {"root_session_id": "root-1", "session_id": "sub-1"},
                })["decision"]
                self.assertEqual(rw["action"], "rewrite", tool)
                self.assertEqual(rw["rewritten_args"], {"holder": "root-1", "session_id": "root-1"}, tool)

                foreign = app.guard_eval({
                    "tool_name": tool,
                    "tokens": [],
                    "args": {"holder": "other-sess", "session_id": "root-1"},
                    "context": {"root_session_id": "root-1"},
                })["decision"]
                self.assertEqual(foreign["action"], "deny", tool)

                ok = app.guard_eval({
                    "tool_name": tool,
                    "tokens": [],
                    "args": {"holder": "root-1", "session_id": "root-1"},
                    "context": {"root_session_id": "root-1"},
                })["decision"]
                self.assertIsNone(ok, tool)

            for tool in ("park", "release"):
                rw = app.guard_eval({
                    "tool_name": tool,
                    "tokens": [],
                    "args": {"target": "slot-1"},
                    "context": {"session_id": "sess-1"},
                })["decision"]
                self.assertEqual(rw["action"], "rewrite", tool)
                self.assertEqual(rw["rewritten_args"], {"holder": "sess-1"}, tool)

                missing_ctx = app.guard_eval({
                    "tool_name": tool,
                    "tokens": [],
                    "args": {"target": "slot-1"},
                    "context": {},
                })["decision"]
                self.assertEqual(missing_ctx["action"], "deny", tool)

            # 2. Coordinator barrier: deny slot_write/slot_edit/slot_put and mutating slot_exec; allow read-only slot_exec.
            for tool in ("slot_write", "slot_edit", "slot_put"):
                dec = app.guard_eval({
                    "tool_name": tool,
                    "tokens": [],
                    "args": {"path": "src/app.py"},
                    "context": {"is_coordinator": True, "session_id": "coord-1"},
                })["decision"]
                self.assertEqual(dec["action"], "deny", tool)
                self.assertIn("coordinator", dec["reason"])

            for mut_cmd in (
                ["rm", "-f", "foo.py"],
                ["git", "commit", "-m", "x"],
                "sh -c 'echo hi > out.txt'",
            ):
                dec = app.guard_eval({
                    "tool_name": "slot_exec",
                    "tokens": mut_cmd if isinstance(mut_cmd, list) else [],
                    "args": {"command": mut_cmd},
                    "context": {"is_coordinator": True, "session_id": "coord-1"},
                })["decision"]
                self.assertEqual(dec["action"], "deny", mut_cmd)

            ro_dec = app.guard_eval({
                "tool_name": "slot_exec",
                "tokens": ["git", "status"],
                "args": {"command": ["git", "status"]},
                "context": {"is_coordinator": True, "session_id": "coord-1"},
            })["decision"]
            self.assertIsNone(ro_dec)

            # 3. Secret protection: lease_token arg, orchestrator.sock, agent-devcontainers-tokens, container_signing.
            lt_dec = app.guard_eval({
                "tool_name": "slot_exec",
                "tokens": [],
                "args": {"nested": {"lease_token": "secret"}},
                "context": {"session_id": "s1"},
            })["decision"]
            self.assertEqual(lt_dec["action"], "deny")
            self.assertIn("lease_token", lt_dec["reason"])

            for secret_tok in (
                "/run/devcontainer-orchestrator/orchestrator.sock",
                str(state_dir / "agent-devcontainers-tokens" / "slot-1.token"),
                "/state/signing/container_signing.key",
            ):
                sec_dec = app.guard_eval({
                    "tool_name": "run_command",
                    "tokens": ["cat", secret_tok],
                    "args": {"CommandLine": f"cat {secret_tok}"},
                    "context": {"session_id": "s1", "state_dir": str(state_dir)},
                })["decision"]
                self.assertEqual(sec_dec["action"], "deny", secret_tok)

            # 4. ssh, docker exec, and non-secret .devcontainer/agent-devcontainer/ edits remain allowed.
            for allowed_call in (
                {"tool_name": "run_command", "tokens": ["ssh", "prod-host", "ls"], "args": {"CommandLine": "ssh prod-host ls"}},
                {"tool_name": "run_command", "tokens": ["docker", "exec", "devcontainer-orchestrator", "ls"], "args": {"CommandLine": "docker exec devcontainer-orchestrator ls"}},
                {"tool_name": "write_file", "tokens": [], "args": {"TargetFile": ".devcontainer/agent-devcontainer/devcontainer.json"}},
            ):
                res = app.guard_eval({**allowed_call, "context": {"session_id": "s1"}})
                self.assertIsNone(res["decision"], allowed_call)

    def test_release_blocked_by_active_circuit_breaker_unless_discard(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = Path(tmp) / "state"
            cb_dir = state_dir / "circuit-breakers"
            cb_dir.mkdir(parents=True)
            (cb_dir / "acme__demo--pr-7.json").write_text(
                json.dumps({"repo": "acme/demo", "pr": 7, "workspace_id": "slot-1234", "branch": "feat/x"}),
                encoding="utf-8",
            )
            calls: list[list[str]] = []

            def fake_runner(cmd, **kwargs):
                calls.append(list(cmd))
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True}), "")

            app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
            app.on_initialize({
                "app": "agent-devcontainers-orchestrator",
                "config": {"repo": "acme/demo", "options": {"transport": "docker"}},
                "env": {"state_dir": str(state_dir)},
            })

            with self.assertRaises(RuntimeError) as ctx:
                app.release({
                    "project_root": "/projects/demo",
                    "workspace_id": "slot-1234",
                    "holder": "sess-1",
                    "discard": False,
                })
            self.assertIn("CIRCUIT_BREAKER", str(ctx.exception))
            self.assertEqual(calls, [])

            res = app.release({
                "project_root": "/projects/demo",
                "workspace_id": "slot-1234",
                "holder": "sess-1",
                "discard": True,
            })
            self.assertEqual(res, {"ok": True, "workspace_id": "slot-1234", "released": True})
            self.assertEqual(len(calls), 1)


if __name__ == "__main__":
    unittest.main()
