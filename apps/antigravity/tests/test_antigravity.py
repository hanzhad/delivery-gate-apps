"""Tests for the antigravity harness, guard binary, and thin deliver.py bridge."""

from __future__ import annotations

import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
_DELIVER_DIR = _APP_DIR / "bundle" / "skills" / "slot-delivery" / "scripts"
for _p in (str(_REPO_ROOT), str(_APP_DIR), str(_DELIVER_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

import antigravity_app  # noqa: E402
import deliver  # noqa: E402
import guard  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class AntigravityTests(unittest.TestCase):
    def test_zero_core_or_adapters_imports(self) -> None:
        for file_path in (
            _APP_DIR / "antigravity_app.py",
            _APP_DIR / "guard.py",
            _DELIVER_DIR / "deliver.py",
        ):
            src = file_path.read_text(encoding="utf-8")
            self.assertNotIn("from core", src, file_path.name)
            self.assertNotIn("import core", src, file_path.name)
            self.assertNotIn("from adapters", src, file_path.name)
            self.assertNotIn("import adapters", src, file_path.name)

    def test_harness_install_check_uninstall_os_aware(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            target = tmp_path / "plugin"
            home = tmp_path / "dg-home"
            app = antigravity_app.AntigravityApp()

            frames = [
                {
                    "api_version": 1,
                    "id": 1,
                    "method": "initialize",
                    "params": {"app": "antigravity", "env": {"home_dir": str(home)}},
                },
                {
                    "api_version": 1,
                    "id": 2,
                    "method": "harness.install",
                    "params": {
                        "target_dir": str(target),
                        "delivery_gate_bin": str(home / "bin" / "delivery-gate.exe"),
                        "os_name": "windows",
                    },
                },
                {
                    "api_version": 1,
                    "id": 3,
                    "method": "harness.check",
                    "params": {
                        "target_dir": str(target),
                        "delivery_gate_bin": str(home / "bin" / "delivery-gate.exe"),
                        "os_name": "windows",
                    },
                },
            ]
            stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
            stdout = io.StringIO()
            self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
            resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
            self.assertTrue(all(r["ok"] for r in resps), resps)
            self.assertTrue(resps[2]["result"]["ok"])

            hooks_cfg = json.loads((target / "hooks.json").read_text(encoding="utf-8"))
            pre_cmd = hooks_cfg["pr-gate-guard"]["PreToolUse"][0]["hooks"][0]["command"]
            self.assertIn("guard.exe", pre_cmd)
            self.assertNotIn("python", pre_cmd.lower())

            mcp_cfg = json.loads((target / "mcp_config.json").read_text(encoding="utf-8"))
            self.assertEqual(
                mcp_cfg["mcpServers"]["delivery-gate-ro"]["command"],
                str(home / "bin" / "delivery-gate.exe"),
            )
            self.assertEqual(
                mcp_cfg["mcpServers"]["delivery-gate-ro"]["args"],
                ["mcp", "--mode", "ro"],
            )

            # Linux hooks.json uses `guard` without `.exe`
            app.harness_install({
                "target_dir": str(target),
                "delivery_gate_bin": "/opt/dg/bin/delivery-gate",
                "os_name": "linux",
            })
            hooks_linux = json.loads((target / "hooks.json").read_text(encoding="utf-8"))
            linux_cmd = hooks_linux["pr-gate-guard"]["Stop"][0]["command"]
            self.assertTrue(linux_cmd.endswith("guard") or linux_cmd.endswith('guard"'))
            self.assertNotIn(".exe", linux_cmd)

            # Drift detection
            (target / "hooks.json").write_text("{}", encoding="utf-8")
            chk_drift = app.harness_check({
                "target_dir": str(target),
                "delivery_gate_bin": "/opt/dg/bin/delivery-gate",
                "os_name": "linux",
            })
            self.assertFalse(chk_drift["ok"])
            self.assertIn("hooks.json", chk_drift["drifted"])

            # Uninstall
            un = app.harness_uninstall({"target_dir": str(target)})
            self.assertTrue(un["ok"])
            self.assertFalse(target.exists())

    def test_guard_layer_a_delivery_gate_home_and_trust_cli(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            dg_home = Path(tmp) / "dg-home"
            state_dir = dg_home / "state"
            wt_file = state_dir / "worktrees" / "acme__demo" / "wt-1" / "src.py"
            lock_file = dg_home / "apps.lock.json"

            with mock.patch.dict(
                os.environ,
                {"DELIVERY_GATE_HOME": str(dg_home), "PR_GATE_STATE_DIR": str(state_dir)},
            ):
                # Write to $DELIVERY_GATE_HOME/apps.lock.json -> denied
                d1 = guard.evaluate_hook({
                    "conversationId": "conv-1",
                    "toolCall": {"name": "write_file", "args": {"TargetFile": str(lock_file)}},
                })
                self.assertEqual(d1["decision"], "deny")

                # Write inside $DELIVERY_GATE_HOME/state/worktrees/** -> allowed
                d2 = guard.evaluate_hook({
                    "conversationId": "conv-1",
                    "toolCall": {"name": "write_file", "args": {"TargetFile": str(wt_file)}},
                })
                self.assertEqual(d2["decision"], "allow")

                # Traversal out of worktrees -> denied
                d3 = guard.evaluate_hook({
                    "conversationId": "conv-1",
                    "toolCall": {
                        "name": "write_file",
                        "args": {"TargetFile": str(state_dir / "worktrees" / ".." / ".." / "apps.lock.json")},
                    },
                })
                self.assertEqual(d3["decision"], "deny")

                # Trust-mutating CLI commands -> force_ask
                for cmd in (
                    "delivery-gate setup --source owner/private-presets",
                    "delivery-gate app source add owner/repo",
                    "delivery-gate app install starter",
                    "delivery-gate app update",
                    "delivery-gate app remove starter",
                    "delivery-gate preset import ./p.json",
                    "delivery-gate upgrade",
                ):
                    res = guard.evaluate_hook({
                        "conversationId": "conv-1",
                        "toolCall": {"name": "run_command", "args": {"CommandLine": cmd}},
                    })
                    self.assertEqual(res["decision"], "force_ask", cmd)

                # Wrapped bash -c trust-mutating CLI -> force_ask
                res_wrap = guard.evaluate_hook({
                    "conversationId": "conv-1",
                    "toolCall": {
                        "name": "run_command",
                        "args": {"CommandLine": 'bash -c "delivery-gate app install github"'},
                    },
                })
                self.assertEqual(res_wrap["decision"], "force_ask")

                # swarm workspace=share -> denied
                res_swarm = guard.evaluate_hook({
                    "conversationId": "conv-1",
                    "toolCall": {"name": "swarm", "args": {"action": "add", "workspace": "share"}},
                })
                self.assertEqual(res_swarm["decision"], "deny")

    def test_guard_layer_b_and_stop_delegation_and_lineage(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 2}', encoding="utf-8")

            brain = tmp_path / "brain"
            root_tp = brain / "root-1" / ".system_generated" / "logs" / "transcript.jsonl"
            child_tp = brain / "child-1" / ".system_generated" / "logs" / "transcript.jsonl"
            root_tp.parent.mkdir(parents=True)
            child_tp.parent.mkdir(parents=True)
            root_tp.write_text(json.dumps({"step_index": 0, "source": "USER_EXPLICIT"}) + "\n", encoding="utf-8")
            child_tp.write_text(json.dumps({"step_index": 0, "source": "SYSTEM", "sender": "root-1"}) + "\n", encoding="utf-8")

            calls: list[tuple[list[str], dict]] = []

            def fake_dg(cmd, **kwargs):
                calls.append((list(cmd), json.loads(kwargs["input"])))
                if "check" in cmd:
                    return subprocess.CompletedProcess(
                        cmd, 0, json.dumps({"decision": "force_ask", "reason": "coordinator barrier"}), ""
                    )
                return subprocess.CompletedProcess(
                    cmd, 0, json.dumps({"decision": "continue", "reason": "open lease"}), ""
                )

            with mock.patch.dict(os.environ, {"PR_GATE_STATE_DIR": str(tmp_path / "state")}):
                res = guard.handle_pre_tool(
                    {
                        "conversationId": "child-1",
                        "transcriptPath": str(child_tp),
                        "cwd": str(repo),
                        "toolCall": {"name": "write_file", "args": {"TargetFile": str(repo / "a.py")}},
                    },
                    dg_runner=fake_dg,
                    dg_bin="delivery-gate",
                )
                self.assertEqual(res["decision"], "force_ask")
                self.assertEqual(calls[0][0], ["delivery-gate", "guard", "check", "--stdin-json", "--json"])
                self.assertEqual(calls[0][1]["root_session_id"], "root-1")
                self.assertFalse(calls[0][1]["is_coordinator"])

                stop_res = guard.handle_stop(
                    {"conversationId": "child-1", "transcriptPath": str(child_tp)},
                    dg_runner=fake_dg,
                    dg_bin="delivery-gate",
                )
                self.assertEqual(stop_res["decision"], "continue")
                self.assertEqual(calls[1][0], ["delivery-gate", "guard", "stop", "--stdin-json", "--json"])
                self.assertEqual(calls[1][1]["root_session_id"], "root-1")

    def test_deliver_py_ndjson_callback_bridge(self) -> None:
        seen_agent_calls: list[dict] = []

        def fake_agent(*, prompt, role, type_name, model, schema, read_only=False):
            seen_agent_calls.append({"prompt": prompt, "role": role, "read_only": read_only})
            return f"done:{role}"

        class FakeProc:
            def __init__(self, *args, **kwargs):
                self.stdin = io.StringIO()
                self._out_lines = [
                    json.dumps({
                        "api_version": 1,
                        "id": 1,
                        "method": "subagent.run",
                        "params": {
                            "role": "Test Writer",
                            "prompt": "Write tests",
                            "read_only": True,
                            "context": {"lease_token": "secret-123", "branch": "feat/x"},
                        },
                    }) + "\n",
                    json.dumps({
                        "api_version": 1,
                        "type": "result",
                        "ok": True,
                        "result": {"waves": [["t1"]], "results": [{"task_id": "t1"}], "sync_warning": None},
                    }) + "\n",
                ]
                self.stdout = iter(self._out_lines)
                self.stderr = io.StringIO("")
                self._rc = None

                # Prevent close() from losing stdin buffer in test assertions
                self._written = ""
                orig_close = self.stdin.close

                def _cap_close():
                    self._written = self.stdin.getvalue()
                    orig_close()

                self.stdin.close = _cap_close  # type: ignore[method-assign]

            def poll(self):
                return self._rc

            def wait(self, timeout=None):
                self._rc = 0
                return 0

            def terminate(self):
                self._rc = -1

        holder: list[FakeProc] = []

        def fake_popen(*args, **kwargs):
            p = FakeProc(*args, **kwargs)
            holder.append(p)
            return p

        out = deliver.run_delivery(
            {"repo": "acme/demo", "tasks": [{"task_id": "t1", "branch": "feat/x"}]},
            agent_fn=fake_agent,
            session_id="sess-1",
            delivery_gate_bin="delivery-gate",
            popen_fn=fake_popen,
        )
        self.assertTrue(out["ok"])
        self.assertEqual(len(seen_agent_calls), 1)
        self.assertTrue(seen_agent_calls[0]["read_only"])
        self.assertNotIn("secret-123", seen_agent_calls[0]["prompt"])
        lines = [json.loads(ln) for ln in holder[0]._written.splitlines() if ln.strip()]
        self.assertEqual(lines[0]["session_id"], "sess-1")
        self.assertEqual(lines[1]["id"], 1)
        self.assertEqual(lines[1]["result"]["output"], "done:Test Writer")


if __name__ == "__main__":
    unittest.main()
