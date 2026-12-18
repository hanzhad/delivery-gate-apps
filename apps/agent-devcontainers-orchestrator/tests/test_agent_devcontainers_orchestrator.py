"""Tests for the agent-devcontainers-orchestrator app."""

from __future__ import annotations

import hashlib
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

from agent_devcontainers_orchestrator import (  # noqa: E402
    AgentDevcontainersOrchestratorApp,
    _scan_local_devcontainer_dir,
)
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

            # 2. Coordinator barrier: deny write/edit/put, mutating exec, and legacy slot_* equivalents; allow read-only exec.
            for tool in (
                "slot_write",
                "slot_edit",
                "slot_put",
                "write",
                "edit",
                "put",
                "mcp_agent-devcontainers-orchestrator-mcp_write",
                "mcp_agent-devcontainers-orchestrator-mcp_edit",
                "mcp_agent-devcontainers-orchestrator-mcp_put",
            ):
                dec = app.guard_eval({
                    "tool_name": tool,
                    "tokens": [],
                    "args": {"path": "src/app.py"},
                    "context": {"is_coordinator": True, "session_id": "coord-1"},
                })["decision"]
                self.assertEqual(dec["action"], "deny", tool)
                self.assertIn("coordinator", dec["reason"])

            for exec_tool in (
                "slot_exec",
                "exec",
                "mcp_agent-devcontainers-orchestrator-mcp_exec",
            ):
                for mut_cmd in (
                    ["rm", "-f", "foo.py"],
                    ["git", "commit", "-m", "x"],
                    "sh -c 'echo hi > out.txt'",
                ):
                    dec = app.guard_eval({
                        "tool_name": exec_tool,
                        "tokens": mut_cmd if isinstance(mut_cmd, list) else [],
                        "args": {"command": mut_cmd},
                        "context": {"is_coordinator": True, "session_id": "coord-1"},
                    })["decision"]
                    self.assertEqual(dec["action"], "deny", (exec_tool, mut_cmd))

                ro_dec = app.guard_eval({
                    "tool_name": exec_tool,
                    "tokens": ["git", "status"],
                    "args": {"command": ["git", "status"]},
                    "context": {"is_coordinator": True, "session_id": "coord-1"},
                })["decision"]
                self.assertIsNone(ro_dec, exec_tool)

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
            cb_file = cb_dir / "acme__demo--pr-7.json"
            cb_file.write_text(
                json.dumps({"repo": "acme/demo", "pr": 7, "workspace_id": "slot-1234", "branch": "feat/x"}),
                encoding="utf-8",
            )
            calls: list[list[str]] = []
            head_sha = "a1b2c3d4" * 5
            tok = "a" * 64

            def fake_runner(cmd, **kwargs):
                calls.append(list(cmd))
                if "acquire" in cmd:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({
                            "ok": True,
                            "slot_id": "slot-1234",
                            "holder": "sess-1",
                            "branch": "feat/x",
                            "state": "active",
                            "lease_token": tok,
                        }),
                        "",
                    )
                if "status" in cmd:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({
                            "ok": True,
                            "slots": [{
                                "slot_id": "slot-1234",
                                "holder": "sess-1",
                                "branch": "feat/x",
                                "head_sha": head_sha,
                                "state": "active",
                                "repos": [{"name": "demo", "branch": "feat/x", "head_sha": head_sha}],
                            }],
                        }),
                        "",
                    )
                if "exec" in cmd:
                    if "log" in cmd:
                        out = f"{head_sha}\x1f\x1ffeat: change\x1e"
                    elif "rev-parse" in cmd:
                        out = f"{head_sha}\n"
                    else:
                        out = ""
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({"exit_code": 0, "stdout": out, "stderr": ""}),
                        "",
                    )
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

            # Clear circuit breaker and verify GateReceipt enforcement on discard=False.
            cb_file.unlink()
            app.acquire({
                "project_root": "/projects/demo",
                "holder": "sess-1",
                "session_id": "sess-1",
            })
            calls.clear()

            with self.assertRaises(RuntimeError) as rc_ctx:
                app.release({
                    "project_root": "/projects/demo",
                    "workspace_id": "slot-1234",
                    "holder": "sess-1",
                    "discard": False,
                })
            self.assertIn("RECEIPT", str(rc_ctx.exception).upper())
            self.assertFalse(any("release" in c for c in calls), calls)

            calls.clear()
            verified_res = app.release({
                "project_root": "/projects/demo",
                "workspace_id": "slot-1234",
                "holder": "sess-1",
                "discard": False,
                "receipt_verified": True,
            })
            self.assertEqual(verified_res, {"ok": True, "workspace_id": "slot-1234", "released": True})
            self.assertTrue(any("release" in c for c in calls), calls)

            app.acquire({
                "project_root": "/projects/demo",
                "holder": "sess-1",
                "session_id": "sess-1",
            })
            calls.clear()
            rc_dir = state_dir / "gate-receipts"
            rc_dir.mkdir(parents=True, exist_ok=True)
            rc_key = hashlib.sha256(f"acme/demo\n{head_sha}".encode("utf-8")).hexdigest()
            (rc_dir / f"{rc_key}.json").write_text(
                json.dumps({
                    "schema": 1,
                    "allow_release": True,
                    "status": "MERGED",
                    "repo": "acme/demo",
                    "pr": 7,
                    "head_sha": head_sha,
                    "base_ref": "main",
                    "merge_commit_oid": None,
                    "override_id": None,
                    "override_session_sha256": None,
                    "recorded_at": "2026-01-01T00:00:00Z",
                }),
                encoding="utf-8",
            )
            receipt_res = app.release({
                "project_root": "/projects/demo",
                "workspace_id": "slot-1234",
                "holder": "sess-1",
                "branch": "feat/x",
                "discard": False,
            })
            self.assertEqual(receipt_res, {"ok": True, "workspace_id": "slot-1234", "released": True})
            self.assertTrue(any("release" in c for c in calls), calls)

    def test_remote_project_root_removed_and_slug_preferred(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertNotIn("remote_project_root", manifest["agent"]["options_schema"]["properties"])
        self.assertNotIn("remote_project_root", (_APP_DIR / "README.md").read_text(encoding="utf-8"))
        src = (_APP_DIR / "agent_devcontainers_orchestrator.py").read_text(encoding="utf-8")
        self.assertNotIn("remote_project_root", src)
        self.assertNotIn("_parse_remote_root", src)

        seen_cmds: list[list[str]] = []

        def fake_runner(cmd, **kwargs):
            seen_cmds.append(list(cmd))
            return subprocess.CompletedProcess(
                cmd, 0, json.dumps({"content": "hi", "sha256": "abc"}), ""
            )

        app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
        app.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {
                "repo": "acme/demo",
                "project_root": "C:\\Users\\user\\IdeaProjects\\demo",
                "options": {"transport": "docker"},
            },
            "env": {},
        })
        self.assertEqual(app.writable_roots({"project_root": "."}), {"writable_roots": []})
        for raw in (
            "acme/demo",
            ".",
            "C:\\Users\\user\\IdeaProjects\\demo",
            "/Users/user/code/demo",
            "/projects/demo",
            "/projects/acme/demo",
        ):
            self.assertEqual(
                app.resolve_project_root({"raw_path": raw})["project_root"],
                "acme/demo",
                raw,
            )
        self.assertEqual(
            app.resolve_project_root({"raw_path": "/projects/other"})["project_root"],
            "/projects/other",
        )
        app.fs_read({"project_root": "/projects/demo", "workspace_id": "@main", "path": "README.md"})
        self.assertIn("acme/demo", seen_cmds[-1])

    def test_acquire_ipc_validation_config_source_inline_and_project_clone(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            state_dir = tmp_path / "state"
            seen_calls: list[tuple[list[str], str | None]] = []
            tok = "d" * 64

            def fake_runner(cmd, **kwargs):
                inp = kwargs.get("input")
                seen_calls.append((list(cmd), inp))
                if cmd[-1] == "ipc":
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({
                            "ok": True,
                            "request_id": json.loads(inp)["request_id"],
                            "payload": {
                                "slot_id": "slot-ipc-1",
                                "lease_token": tok,
                                "holder": "sess-1",
                                "branch": "main",
                                "state": "active",
                                "devcontainer_source": "local",
                                "devcontainer_sha256": "deadbeef",
                                "differs_from_remote": True,
                            },
                        }),
                        "",
                    )
                if "clone" in cmd:
                    return subprocess.CompletedProcess(
                        cmd,
                        0,
                        json.dumps({
                            "project_key": "12345678",
                            "project_label": "demo",
                            "repo_root": "/projects/acme/demo",
                            "remote_url": "https://github.com/acme/demo.git",
                            "branch": "main",
                            "cloned": True,
                        }),
                        "",
                    )
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    json.dumps({
                        "ok": True,
                        "slot_id": "slot-cli-1",
                        "lease_token": tok,
                        "holder": "sess-1",
                        "branch": "main",
                        "state": "active",
                        "devcontainer_source": "inline",
                        "devcontainer_sha256": "cafebabe",
                    }),
                    "",
                )

            app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
            app.on_initialize({
                "app": "agent-devcontainers-orchestrator",
                "config": {"repo": "acme/demo", "options": {"transport": "docker"}},
                "env": {"state_dir": str(state_dir)},
            })

            cloned = app.project_clone({"repo": "acme/demo"})
            self.assertTrue(cloned["cloned"])
            self.assertEqual(seen_calls[-1][0][-4:], ["project", "clone", "acme/demo", "--json"])

            res = app.acquire({
                "project_root": "acme/demo",
                "holder": "sess-1",
                "config_source": "local",
                "devcontainer_files": {"devcontainer.json": '{"image":"python:3.12"}'},
            })
            self.assertEqual(res["workspace_id"], "slot-ipc-1")
            self.assertEqual(res["devcontainer_source"], "local")
            self.assertEqual(res["devcontainer_sha256"], "deadbeef")
            self.assertIs(res["differs_from_remote"], True)
            cmd, inp = seen_calls[-1]
            self.assertEqual(cmd[-1], "ipc")
            ipc_req = json.loads(inp or "{}")
            self.assertEqual(ipc_req["method"], "acquire")
            self.assertEqual(ipc_req["payload"]["config_source"], "local")
            self.assertEqual(
                ipc_req["payload"]["devcontainer_files"],
                {"devcontainer.json": '{"image":"python:3.12"}'},
            )

            ephemeral = app.acquire({
                "holder": "sess-1",
                "inline_json": '{"image":"alpine:3.20"}',
                "config_source": "remote",
            })
            self.assertEqual(ephemeral["workspace_id"], "slot-cli-1")
            self.assertEqual(ephemeral["devcontainer_source"], "inline")
            cli_cmd = seen_calls[-1][0]
            self.assertIn("--inline-json", cli_cmd)
            self.assertIn("--config-source", cli_cmd)

            # Client-side validation blocks secrets, traversal, absolute paths, >256 files, >1 MiB, symlinks.
            for bad_files in (
                {".env": "A=1"},
                {"sub/prod.env": "A=1"},
                {".env.local": "A=1"},
                {"cert.pem": "x"},
                {"priv.key": "x"},
                {"../escape.json": "{}"},
                {"/etc/passwd": "x"},
                {"C:\\secret.txt": "x"},
                {f"f{i}.txt": "x" for i in range(257)},
                {"big.txt": "x" * ((1 << 20) + 1)},
            ):
                with self.assertRaises((ValueError, PermissionError), msg=str(list(bad_files)[:2])):
                    app.acquire({
                        "project_root": "acme/demo",
                        "holder": "sess-1",
                        "devcontainer_files": bad_files,
                    })

            with self.assertRaises(ValueError):
                app.acquire({"project_root": "acme/demo", "holder": "sess-1", "config_source": "bad"})

            local_repo = tmp_path / "repo"
            (local_repo / ".devcontainer").mkdir(parents=True)
            (local_repo / ".devcontainer" / "devcontainer.json").write_text('{"image":"x"}', encoding="utf-8")
            local_res = app.acquire({"project_root": str(local_repo), "holder": "sess-1"})
            self.assertEqual(local_res["workspace_id"], "slot-ipc-1")
            sent_files = json.loads(seen_calls[-1][1] or "{}")["payload"]["devcontainer_files"]
            self.assertEqual(sent_files, {"devcontainer.json": '{"image":"x"}'})

            # Fail closed when .devcontainer/ contains secret files (.env, *.pem, *.key).
            for secret_name in (".env", ".env.local", "cert.pem", "priv.key"):
                secret_path = local_repo / ".devcontainer" / secret_name
                secret_path.write_text("SECRET=1", encoding="utf-8")
                try:
                    with self.assertRaises(ValueError, msg=secret_name):
                        _scan_local_devcontainer_dir(local_repo)
                    with self.assertRaises(ValueError, msg=secret_name):
                        app.acquire({"project_root": str(local_repo), "holder": "sess-1"})
                finally:
                    secret_path.unlink()

            try:
                (local_repo / ".devcontainer" / "link.json").symlink_to(local_repo / ".devcontainer" / "devcontainer.json")
            except OSError:
                pass
            else:
                with self.assertRaises(PermissionError):
                    app.acquire({"project_root": str(local_repo), "holder": "sess-1"})

    def test_structured_errors_devcontainer_missing_and_ram_locked(self) -> None:
        def missing_runner(cmd, **kwargs):
            return subprocess.CompletedProcess(
                cmd,
                1,
                json.dumps({
                    "ok": False,
                    "error": {
                        "code": "ERR_DEVCONTAINER_MISSING",
                        "message": "no devcontainer.json configuration found",
                    },
                }),
                "",
            )

        app_missing = AgentDevcontainersOrchestratorApp(runner=missing_runner)
        with self.assertRaises(RuntimeError) as ctx_m:
            app_missing.acquire({
                "project_root": "acme/demo",
                "holder": "sess-1",
                "devcontainer_files": {"README.md": "hi"},
            })
        self.assertIn("ERR_DEVCONTAINER_MISSING", str(ctx_m.exception))
        self.assertIn("devcontainer.json", str(ctx_m.exception))

        def locked_runner(cmd, **kwargs):
            return subprocess.CompletedProcess(
                cmd,
                1,
                json.dumps({
                    "ok": False,
                    "error": {
                        "code": "ERR_RAM_LOCKED",
                        "message": "RAM secret is locked",
                        "key": "github_default",
                    },
                }),
                "",
            )

        app_locked = AgentDevcontainersOrchestratorApp(runner=locked_runner)
        with self.assertRaises(RuntimeError) as ctx_l:
            app_locked.acquire({
                "project_root": "acme/demo",
                "holder": "sess-1",
                "devcontainer_files": {"devcontainer.json": "{}"},
            })
        self.assertIn("ERR_RAM_LOCKED", str(ctx_l.exception))
        self.assertIn("devcontainer-orchestrator auth-unlock --key github_default", str(ctx_l.exception))

    def test_guard_foreign_holder_rewrites_and_ro_test_exemptions(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = Path(tmp) / "state"
            app = AgentDevcontainersOrchestratorApp()
            app.on_initialize({
                "app": "agent-devcontainers-orchestrator",
                "config": {"options": {"transport": "docker"}},
                "env": {"state_dir": str(state_dir)},
            })

            for tool in ("acquire", "slot_acquire", "resume", "slot_resume"):
                for h_in in (
                    "",
                    "sub-1",
                    "agent",
                    "worker",
                    "coordinator",
                    "subagent",
                    "user",
                    "default",
                    "owner",
                    "main",
                    "assistant",
                ):
                    rw = app.guard_eval({
                        "tool_name": tool,
                        "tokens": [],
                        "args": {"project": "acme/demo", "holder": h_in},
                        "context": {"root_session_id": "root-1", "session_id": "sub-1"},
                    })["decision"]
                    self.assertEqual(rw["action"], "rewrite", (tool, h_in))
                    self.assertEqual(rw["rewritten_args"], {"holder": "root-1", "session_id": "root-1"})

                for bad_holder in ("other-sess", "550e8400-e29b-41d4-a716-446655440000"):
                    denied = app.guard_eval({
                        "tool_name": tool,
                        "tokens": [],
                        "args": {"holder": bad_holder, "session_id": "root-1"},
                        "context": {"root_session_id": "root-1", "session_id": "sub-1"},
                    })["decision"]
                    self.assertEqual(denied["action"], "deny", (tool, bad_holder))
                    self.assertIn("omit holder or pass your own session id", denied["reason"])

            # RO search/list tools and unittest/pytest commands are exempt from string heuristics.
            for ro_call in (
                {"tool_name": "read_file", "args": {"TargetFile": "tests/test_lease_token.py"}},
                {"tool_name": "grep_search", "args": {"Query": "lease_token", "SearchPath": "apps/"}},
                {"tool_name": "find_by_name", "args": {"Pattern": "*container_signing*", "SearchDirectory": "apps/"}},
                {"tool_name": "list_dir", "args": {"DirectoryPath": "apps/agent-devcontainers-orchestrator"}},
                {"tool_name": "slot_read", "args": {"target": "@main", "path": "docs/container_signing.md"}},
                {"tool_name": "slot_grep", "args": {"target": "@main", "pattern": "orchestrator.sock"}},
                {"tool_name": "slot_glob", "args": {"target": "@main", "pattern": "*lease_token*"}},
                {"tool_name": "read", "args": {"target": "@main", "path": "docs/container_signing.md"}},
                {"tool_name": "grep", "args": {"target": "@main", "pattern": "orchestrator.sock"}},
                {"tool_name": "glob", "args": {"target": "@main", "pattern": "*lease_token*"}},
                {"tool_name": "mcp_agent-devcontainers-orchestrator-mcp_read", "args": {"target": "@main", "path": "docs/container_signing.md"}},
                {"tool_name": "mcp_agent-devcontainers-orchestrator-mcp_grep", "args": {"target": "@main", "pattern": "orchestrator.sock"}},
                {"tool_name": "mcp_agent-devcontainers-orchestrator-mcp_glob", "args": {"target": "@main", "pattern": "*lease_token*"}},
            ):
                res = app.guard_eval({**ro_call, "tokens": [], "context": {"session_id": "s1", "state_dir": str(state_dir)}})
                self.assertIsNone(res["decision"], ro_call)

            for test_cmd in (
                ["python3", "-m", "unittest", "-k", "lease_token"],
                ["pytest", "-k", "container_signing"],
                ["python3", "-m", "pytest", "-k", "orchestrator.sock"],
            ):
                res = app.guard_eval({
                    "tool_name": "run_command",
                    "tokens": test_cmd,
                    "args": {"CommandLine": " ".join(test_cmd)},
                    "context": {"session_id": "s1", "state_dir": str(state_dir)},
                })
                self.assertIsNone(res["decision"], test_cmd)

            # Protected paths remain denied even in RO tools or test commands.
            for bad_ro in (
                {"tool_name": "read_file", "args": {"TargetFile": ".devcontainer/agent-devcontainer/agent.env"}},
                {"tool_name": "slot_read", "args": {"target": "slot-1", "path": "/state/leases/slot-1.json"}},
                {"tool_name": "read", "args": {"target": "slot-1", "path": "/state/leases/slot-1.json"}},
                {"tool_name": "list_dir", "args": {"DirectoryPath": "/state/auth/"}},
            ):
                dec = app.guard_eval({**bad_ro, "tokens": [], "context": {"session_id": "s1", "state_dir": str(state_dir)}})["decision"]
                self.assertEqual(dec["action"], "deny", bad_ro)

            bad_test = app.guard_eval({
                "tool_name": "run_command",
                "tokens": ["pytest", "/state/signing/container_signing.key"],
                "args": {"CommandLine": "pytest /state/signing/container_signing.key"},
                "context": {"session_id": "s1", "state_dir": str(state_dir)},
            })["decision"]
            self.assertEqual(bad_test["action"], "deny")

    def test_version_is_0_3_0(self) -> None:
        self.assertEqual(AgentDevcontainersOrchestratorApp.version, "0.3.0")
        app = AgentDevcontainersOrchestratorApp()
        init_res = app.handle_initialize({"app": "agent-devcontainers-orchestrator"})
        self.assertEqual(init_res["version"], "0.3.0")

    def test_fs_edit_forwards_replace_all(self) -> None:
        seen_bodies: list[dict] = []

        def fake_runner(cmd, **kwargs):
            inp = kwargs.get("input")
            if inp:
                seen_bodies.append(json.loads(inp))
            if "edit" in cmd:
                return subprocess.CompletedProcess(
                    cmd, 0, json.dumps({"sha256": "newsha", "replacements": 3}), ""
                )
            return subprocess.CompletedProcess(
                cmd, 0, json.dumps({"content": "a\na\n", "sha256": "oldsha"}), ""
            )

        app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
        app.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"options": {"transport": "docker"}},
            "env": {},
        })

        res_all = app.fs_edit({
            "project_root": "/projects/demo",
            "workspace_id": "slot-1",
            "path": "a.txt",
            "edits": [{"old_string": "a", "new_string": "b", "replace_all": True}],
            "expected_sha256": "oldsha",
        })
        self.assertEqual(res_all["replacements"], 3)
        self.assertIs(seen_bodies[-1].get("replace_all"), True)

        app.fs_edit({
            "project_root": "/projects/demo",
            "workspace_id": "slot-1",
            "path": "a.txt",
            "edits": [{"old_string": "a", "new_string": "b"}],
            "expected_sha256": "oldsha",
        })
        self.assertFalse(seen_bodies[-1].get("replace_all", False))

    def test_guard_cli_acquire_validates_and_rewrites_holder(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = Path(tmp) / "state"
            app = AgentDevcontainersOrchestratorApp()
            app.on_initialize({
                "app": "agent-devcontainers-orchestrator",
                "config": {"options": {"transport": "docker"}},
                "env": {"state_dir": str(state_dir)},
            })
            ctx = {"root_session_id": "root-1", "session_id": "sub-1", "state_dir": str(state_dir)}

            for bad_tokens in (
                ["devcontainer-orchestrator", "operator", "acquire", "--project", "/projects/demo", "--holder", "other-sess", "--session", "root-1"],
                ["devcontainer-orchestrator", "operator", "acquire", "--project", "/projects/demo", "--holder=other-sess", "--session=root-1"],
                ["devcontainer-orchestrator", "operator", "acquire", "--project", "/projects/demo", "--holder", "other-sess"],
            ):
                dec = app.guard_eval({
                    "tool_name": "run_command",
                    "tokens": bad_tokens,
                    "context": ctx,
                })["decision"]
                self.assertIsNotNone(dec, bad_tokens)
                self.assertEqual(dec["action"], "deny", bad_tokens)

            for rw_holder in ("", "sub-1", "agent", "worker"):
                dec = app.guard_eval({
                    "tool_name": "run_command",
                    "tokens": [
                        "devcontainer-orchestrator",
                        "operator",
                        "acquire",
                        "--project",
                        "/projects/demo",
                        "--holder",
                        rw_holder,
                        "--session",
                        "root-1",
                    ],
                    "context": ctx,
                })["decision"]
                self.assertIsNotNone(dec, rw_holder)
                self.assertEqual(dec["action"], "rewrite", rw_holder)
                self.assertIn("--holder root-1", dec["rewritten_command"], rw_holder)

            ok_dec = app.guard_eval({
                "tool_name": "run_command",
                "tokens": [
                    "devcontainer-orchestrator",
                    "operator",
                    "acquire",
                    "--project",
                    "/projects/demo",
                    "--holder",
                    "root-1",
                    "--session",
                    "root-1",
                ],
                "context": ctx,
            })["decision"]
            self.assertIsNone(ok_dec)

    def test_manifest_declares_workspace_id_keys(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(
            manifest["guard"]["payload_mapping"]["workspace_id_keys"],
            ["target", "slot_id", "workspace_id"],
        )

    def test_manifest_declares_v2_short_and_legacy_slot_tools(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        guard = manifest["guard"]
        v2_short = ("status", "write", "edit", "exec", "read", "grep", "glob", "diff", "put")
        legacy = (
            "slot_acquire",
            "slot_release",
            "slot_status",
            "slot_resume",
            "slot_write",
            "slot_edit",
            "slot_exec",
            "slot_read",
            "slot_grep",
            "slot_glob",
            "slot_diff",
            "slot_park",
            "slot_put",
            "acquire",
            "release",
            "resume",
            "park",
        )
        for name in (*legacy, *v2_short):
            self.assertIn(name, guard["mcp_tool_suffixes"], name)
            self.assertIn(name, guard["trigger_tools"], name)
        for name in ("slot_write", "slot_edit", "slot_put", "write", "edit", "put"):
            self.assertIn(name, guard["mutating_tools"], name)
            self.assertIn(name, guard["coordinator_blocked_tools"], name)
        for name in ("slot_exec", "exec"):
            self.assertIn(name, guard["exec_tools"], name)

    def test_commit_log_uses_slotfs_and_handles_case_variants(self) -> None:
        seen: list[tuple[list[str], dict]] = []

        def fake_runner(cmd, **kwargs):
            inp = json.loads(kwargs["input"]) if kwargs.get("input") else {}
            seen.append((list(cmd), inp))
            return subprocess.CompletedProcess(
                cmd,
                0,
                json.dumps({
                    "target": "slot-1",
                    "commits": [
                        {"sha": "a" * 40, "message": "first\n", "parents": ["0" * 40]},
                        {"SHA": "b" * 40, "Message": "second\r\n", "Parents": ["a" * 40]},
                    ],
                }),
                "",
            )

        app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
        app.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"options": {"transport": "docker"}},
            "env": {},
        })

        res = app.commit_log({
            "project_root": "/projects/demo",
            "workspace_id": "slot-1",
            "base_ref": "main",
        })
        self.assertEqual(
            res["commits"],
            [
                {"sha": "a" * 40, "message": "first", "parents": ["0" * 40]},
                {"sha": "b" * 40, "message": "second", "parents": ["a" * 40]},
            ],
        )
        cmd, body = seen[-1]
        self.assertIn("fs", cmd)
        self.assertIn("log", cmd)
        self.assertEqual(body["op"], "log")
        self.assertEqual(body["base_ref"], "main")

        res_no_base = app.commit_log({
            "project_root": "/projects/demo",
            "workspace_id": "slot-1",
        })
        self.assertEqual(len(res_no_base["commits"]), 2)
        self.assertNotIn("base_ref", seen[-1][1])

        with self.assertRaises(ValueError):
            app.commit_log({
                "project_root": "/projects/demo",
                "workspace_id": "slot-1",
                "base_ref": "--evil",
            })

    def test_commit_log_falls_back_to_git_exec_only_on_unsupported_op(self) -> None:
        calls: list[list[str]] = []

        def fallback_runner(cmd, **kwargs):
            calls.append(list(cmd))
            if "fs" in cmd and "log" in cmd:
                return subprocess.CompletedProcess(
                    cmd,
                    1,
                    json.dumps({"ok": False, "error": {"code": "ERR_INVALID_ARGUMENT", "message": "unsupported slotfs op: log"}}),
                    "",
                )
            if "exec" in cmd:
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    json.dumps({"exit_code": 0, "stdout": f"\x1e{'c' * 40}\x1f{'0' * 40}\x1ffallback msg\n", "stderr": ""}),
                    "",
                )
            raise AssertionError(f"unexpected cmd: {cmd}")

        app = AgentDevcontainersOrchestratorApp(runner=fallback_runner)
        app.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"options": {"transport": "docker"}},
            "env": {},
        })
        app._lease_tokens["slot-1"] = "tok-secret-123"
        res = app.commit_log({
            "project_root": "/projects/demo",
            "workspace_id": "slot-1",
            "base_ref": "main",
        })
        self.assertEqual(
            res["commits"],
            [{"sha": "c" * 40, "message": "fallback msg", "parents": ["0" * 40]}],
        )
        self.assertEqual(len(calls), 2)

        def err_runner(cmd, **kwargs):
            calls.append(list(cmd))
            return subprocess.CompletedProcess(
                cmd,
                1,
                json.dumps({"ok": False, "error": {"code": "ERR_SLOT_NOT_FOUND", "message": "slot missing"}}),
                "",
            )

        calls.clear()
        app_err = AgentDevcontainersOrchestratorApp(runner=err_runner)
        app_err.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"options": {"transport": "docker"}},
            "env": {},
        })
        app_err._lease_tokens["slot-1"] = "tok-secret-123"
        with self.assertRaisesRegex(RuntimeError, "slot missing"):
            app_err.commit_log({"project_root": "/projects/demo", "workspace_id": "slot-1"})
        self.assertEqual(len(calls), 1)

    def test_compare_commits_uses_slotfs_checks_truncated_and_fallback(self) -> None:
        sample_diff = (
            "diff --git a/a.py b/a.py\n"
            "--- a/a.py\n"
            "+++ b/a.py\n"
            "@@ -1 +1,2 @@\n"
            " x = 1\n"
            "+y = 2\n"
        )
        seen: list[tuple[list[str], dict]] = []

        def ok_runner(cmd, **kwargs):
            inp = json.loads(kwargs["input"]) if kwargs.get("input") else {}
            seen.append((list(cmd), inp))
            return subprocess.CompletedProcess(
                cmd,
                0,
                json.dumps({"target": "slot-1", "diff": sample_diff, "truncated": False}),
                "",
            )

        app = AgentDevcontainersOrchestratorApp(runner=ok_runner)
        app.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"options": {"transport": "docker"}},
            "env": {},
        })
        res = app.compare_commits({
            "project_root": "/projects/demo",
            "workspace_id": "slot-1",
            "base_oid": "a" * 40,
            "head_oid": "b" * 40,
        })
        self.assertEqual(len(res["files"]), 1)
        self.assertEqual(res["files"][0]["path"], "a.py")
        self.assertEqual(res["files"][0]["additions"], 1)
        self.assertEqual(seen[-1][1]["op"], "compare")
        self.assertEqual(seen[-1][1]["base_oid"], "a" * 40)
        self.assertEqual(seen[-1][1]["head_oid"], "b" * 40)

        def trunc_runner(cmd, **kwargs):
            return subprocess.CompletedProcess(
                cmd,
                0,
                json.dumps({"target": "slot-1", "diff": sample_diff, "truncated": True}),
                "",
            )

        app_trunc = AgentDevcontainersOrchestratorApp(runner=trunc_runner)
        app_trunc.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"options": {"transport": "docker"}},
            "env": {},
        })
        with self.assertRaisesRegex(RuntimeError, "truncated"):
            app_trunc.compare_commits({
                "project_root": "/projects/demo",
                "workspace_id": "slot-1",
                "base_oid": "a" * 40,
                "head_oid": "b" * 40,
            })

        fb_calls: list[list[str]] = []

        def fallback_runner(cmd, **kwargs):
            fb_calls.append(list(cmd))
            if "fs" in cmd and "compare" in cmd:
                return subprocess.CompletedProcess(
                    cmd,
                    1,
                    json.dumps({"ok": False, "error": {"code": "ERR_INVALID_ARGUMENT", "message": "unsupported slotfs op: compare"}}),
                    "",
                )
            return subprocess.CompletedProcess(
                cmd,
                0,
                json.dumps({"exit_code": 0, "stdout": sample_diff, "stderr": ""}),
                "",
            )

        app_fb = AgentDevcontainersOrchestratorApp(runner=fallback_runner)
        app_fb.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"options": {"transport": "docker"}},
            "env": {},
        })
        app_fb._lease_tokens["slot-1"] = "tok-secret-123"
        res_fb = app_fb.compare_commits({
            "project_root": "/projects/demo",
            "workspace_id": "slot-1",
            "base_oid": "a" * 40,
            "head_oid": "b" * 40,
        })
        self.assertEqual(res_fb["files"][0]["path"], "a.py")
        self.assertEqual(len(fb_calls), 2)

        with self.assertRaises(ValueError):
            app.compare_commits({
                "project_root": "/projects/demo",
                "workspace_id": "slot-1",
                "base_oid": "-bad",
                "head_oid": "b" * 40,
            })

    def test_ex_caches_windows_wsl_fallback(self) -> None:
        from unittest import mock
        import agent_devcontainers_orchestrator as ado

        called_cmds: list[list[str]] = []

        def fake_run_proc(cmd, *, inp=None, timeout=None):
            called_cmds.append(list(cmd))
            if cmd[0] == "docker":
                raise FileNotFoundError("docker not found")
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"slots": []}), "")

        app = AgentDevcontainersOrchestratorApp()
        app.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"options": {"transport": "docker"}},
            "env": {},
        })
        with mock.patch.object(ado.os, "name", "nt"), mock.patch.object(
            ado.shutil, "which", return_value="C:\\Windows\\System32\\wsl.exe"
        ), mock.patch.object(ado, "_run_proc", side_effect=fake_run_proc):
            app._ex(["operator", "status", "--json"])
            app._ex(["operator", "status", "--json"])

        self.assertEqual(len(called_cmds), 3)
        self.assertEqual(called_cmds[0][0], "docker")
        self.assertEqual(called_cmds[1][:2], ["wsl.exe", "-e"])
        self.assertEqual(called_cmds[2][:2], ["wsl.exe", "-e"])

    def test_status_cross_repo_fallback_and_repo_in_lease_dict(self) -> None:
        calls: list[list[str]] = []

        def fake_runner(cmd, **kwargs):
            calls.append(list(cmd))
            if "--project" in cmd:
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"slots": []}), "")
            return subprocess.CompletedProcess(
                cmd,
                0,
                json.dumps({
                    "slots": [
                        {
                            "slot_id": "slot-other",
                            "holder": "sess-1",
                            "session_sha256": "a" * 64,
                            "state": "active",
                            "repo_root": "/projects/hanzhad/delivery-gate-apps",
                            "repos": [
                                {
                                    "name": "delivery-gate-apps",
                                    "branch": "fix/42",
                                    "remote_url": "https://github.com/hanzhad/delivery-gate-apps.git",
                                }
                            ],
                        }
                    ]
                }),
                "",
            )

        app = AgentDevcontainersOrchestratorApp(runner=fake_runner)
        app.on_initialize({
            "app": "agent-devcontainers-orchestrator",
            "config": {"repo": "hanzhad/delivery-gate", "options": {"transport": "docker"}},
            "env": {},
        })
        res = app.status({
            "project_root": "/projects/hanzhad/delivery-gate",
            "workspace_id": "slot-other",
        })
        self.assertEqual(len(calls), 2)
        self.assertIn("--project", calls[0])
        self.assertNotIn("--project", calls[1])
        self.assertEqual(len(res["leases"]), 1)
        self.assertEqual(res["leases"][0]["workspace_id"], "slot-other")
        self.assertEqual(res["leases"][0]["repo"], "hanzhad/delivery-gate-apps")

    def test_a14_rules_and_skill_narrow_slots_and_prioritize_update_branch(self) -> None:
        app_dir = Path(__file__).resolve().parents[1]
        agents_md = (app_dir / "AGENTS.md").read_text(encoding="utf-8")
        skill_md = (app_dir / "SKILL.md").read_text(encoding="utf-8")
        for doc_name, text in (("AGENTS.md", agents_md), ("SKILL.md", skill_md)):
            self.assertIn("agent-devcontainers-orchestrator_mcp", text, doc_name)
            self.assertIn("gh pr update-branch <PR> --rebase", text, doc_name)
            self.assertIn("mutating tests", text.lower(), doc_name)


if __name__ == "__main__":
    unittest.main()
