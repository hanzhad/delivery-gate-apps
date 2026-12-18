"""Tests for the antigravity harness and standalone guard binary."""

from __future__ import annotations

import io
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

import antigravity_app  # noqa: E402
import guard  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class AntigravityTests(unittest.TestCase):
    def test_zero_core_or_adapters_imports(self) -> None:
        for file_path in (
            _APP_DIR / "antigravity_app.py",
            _APP_DIR / "guard.py",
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
            dg_exe = home / "bin" / "delivery-gate.exe"
            dg_exe.parent.mkdir(parents=True, exist_ok=True)
            dg_exe.write_bytes(b"bin")
            guard_exe = home / "apps" / "antigravity" / "guard.exe"
            guard_exe.parent.mkdir(parents=True, exist_ok=True)
            guard_exe.write_bytes(b"bin")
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
            matcher = hooks_cfg["pr-gate-guard"]["PreToolUse"][0]["matcher"]
            self.assertIn("call_mcp_tool", matcher)
            self.assertIn("mcp_.*", matcher)
            for removed_tok in ("acquire", "resume", "park", "release", "slot_"):
                self.assertNotIn(removed_tok, matcher)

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

    def test_gemini_config_narrowing(self) -> None:
        plugin_abs = str(Path.home() / ".gemini" / "config" / "plugins" / "delivery-gate" / "hooks.json")
        mcp_abs = str(Path.home() / ".gemini" / "config" / "mcp_config.json")
        other_plugin_abs = str(Path.home() / ".gemini" / "config" / "plugins" / "other" / "cfg.json")

        # Writes to ~/.gemini/config/plugins/delivery-gate/** -> denied
        for payload in (
            {"toolCall": {"name": "write_file", "args": {"TargetFile": "~/.gemini/config/plugins/delivery-gate/hooks.json"}}},
            {"toolCall": {"name": "edit_file", "args": {"Path": ".gemini/config/plugins/delivery-gate/rules/AGENTS.md"}}},
            {"toolCall": {"name": "write_file", "args": {"TargetFile": plugin_abs}}},
            {"toolCall": {"name": "run_command", "args": {"CommandLine": "rm ~/.gemini/config/plugins/delivery-gate/hooks.json"}}},
        ):
            res = guard.evaluate_hook({"conversationId": "conv-1", **payload})
            self.assertEqual(res["decision"], "deny", payload)
            self.assertEqual(res["reason"], "~/.gemini/config/plugins/delivery-gate/** protected")

        # Reads to ~/.gemini/config/plugins/delivery-gate/** -> allowed
        read_res = guard.evaluate_hook({
            "conversationId": "conv-1",
            "toolCall": {"name": "read_file", "args": {"Path": plugin_abs}},
        })
        self.assertEqual(read_res["decision"], "allow")

        # Writes to other ~/.gemini/config/** paths (including mcp_config.json) -> allowed
        for payload in (
            {"toolCall": {"name": "write_file", "args": {"TargetFile": "~/.gemini/config/mcp_config.json"}}},
            {"toolCall": {"name": "edit_file", "args": {"Path": mcp_abs}}},
            {"toolCall": {"name": "write_file", "args": {"TargetFile": other_plugin_abs}}},
            {"toolCall": {"name": "run_command", "args": {"CommandLine": "touch ~/.gemini/config/mcp_config.json"}}},
            {"cwd": str(Path.home() / ".gemini" / "config"), "toolCall": {"name": "write_file", "args": {"TargetFile": "mcp_config.json"}}},
            {"cwd": str(Path.home() / ".gemini" / "config" / "plugins" / "delivery-gate"), "toolCall": {"name": "write_file", "args": {"TargetFile": "../../mcp_config.json"}}},
        ):
            res = guard.evaluate_hook({"conversationId": "conv-1", **payload})
            self.assertEqual(res["decision"], "allow", payload)

    def test_gemini_config_traversal_cwd_and_shell_bypass_regressions(self) -> None:
        gemini_cfg = Path.home() / ".gemini" / "config"
        dg_plugin = gemini_cfg / "plugins" / "delivery-gate"

        # 1. Path traversal (..) and home-var / backslash normalization
        traversal_and_cwd_cases = [
            {"toolCall": {"name": "write_file", "args": {"TargetFile": "~/.gemini/config/other/../plugins/delivery-gate/hooks.json"}}},
            {"toolCall": {"name": "write_file", "args": {"TargetFile": "~\\.gemini\\config\\other\\..\\plugins\\delivery-gate\\hooks.json"}}},
            {"toolCall": {"name": "edit_file", "args": {"Path": ".gemini/config/other/../plugins/delivery-gate/hooks.json"}}},
            {"toolCall": {"name": "write_file", "args": {"TargetFile": "$HOME/.gemini/config/plugins/delivery-gate/hooks.json"}}},
            {"toolCall": {"name": "write_file", "args": {"TargetFile": "${HOME}/.gemini/config/other/../plugins/delivery-gate/hooks.json"}}},
            {"toolCall": {"name": "write_file", "args": {"TargetFile": "%USERPROFILE%\\.gemini\\config\\plugins\\delivery-gate\\hooks.json"}}},
            {"cwd": str(gemini_cfg), "toolCall": {"name": "write_file", "args": {"TargetFile": "plugins/delivery-gate/hooks.json"}}},
            {"cwd": str(dg_plugin), "toolCall": {"name": "write_file", "args": {"TargetFile": "hooks.json"}}},
            {"cwd": str(gemini_cfg / "other"), "toolCall": {"name": "edit_file", "args": {"Path": "..\\plugins\\delivery-gate\\hooks.json"}}},
        ]
        for payload in traversal_and_cwd_cases:
            res = guard.evaluate_hook({"conversationId": "conv-1", **payload})
            self.assertEqual(res["decision"], "deny", payload)
            self.assertEqual(res["reason"], "~/.gemini/config/plugins/delivery-gate/** protected")

        # 2. PowerShell, cmd /c, inline env assignment, and backslash shell commands
        shell_bypass_cases = [
            "rm ~/.gemini/config/other/../plugins/delivery-gate/hooks.json",
            "rm %USERPROFILE%\\.gemini\\config\\plugins\\delivery-gate\\hooks.json",
            "rm ~\\.gemini\\config\\plugins\\delivery-gate\\hooks.json",
            "FOO=1 rm ~/.gemini/config/plugins/delivery-gate/hooks.json",
            "FOO=1 BAR=2 rm .gemini/config/other/../plugins/delivery-gate/hooks.json",
            "powershell Set-Content ~/.gemini/config/plugins/delivery-gate/hooks.json test",
            'powershell "Set-Content ~/.gemini/config/plugins/delivery-gate/hooks.json test"',
            'powershell -Command "Remove-Item ~/.gemini/config/plugins/delivery-gate/hooks.json"',
            'powershell -NoProfile -Command "Remove-Item %USERPROFILE%\\.gemini\\config\\plugins\\delivery-gate\\hooks.json"',
            "cmd /c del ~/.gemini/config/plugins/delivery-gate/hooks.json",
            "cmd /c del %USERPROFILE%\\.gemini\\config\\plugins\\delivery-gate\\hooks.json",
            'cmd /c "move a.json .gemini/config/other/../plugins/delivery-gate/hooks.json"',
        ]
        for cmd in shell_bypass_cases:
            res = guard.evaluate_hook({
                "conversationId": "conv-1",
                "toolCall": {"name": "run_command", "args": {"CommandLine": cmd}},
            })
            self.assertEqual(res["decision"], "deny", cmd)
            self.assertEqual(res["reason"], "~/.gemini/config/plugins/delivery-gate/** protected")

        # 3. Legitimate writes to mcp_config.json and reads to plugins/delivery-gate/** remain allowed
        for cmd in (
            "powershell Set-Content ~/.gemini/config/mcp_config.json '{}'",
            "cmd /c del %USERPROFILE%\\.gemini\\config\\mcp_config.json",
            "FOO=1 rm ~/.gemini/config/plugins/other-plugin/cfg.json",
            "cat ~/.gemini/config/plugins/delivery-gate/hooks.json",
        ):
            res = guard.evaluate_hook({
                "conversationId": "conv-1",
                "toolCall": {"name": "run_command", "args": {"CommandLine": cmd}},
            })
            self.assertEqual(res["decision"], "allow", cmd)

    def test_removed_foreign_layer_a_rules_and_generic_secrets(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            dc_dir = repo / ".devcontainer" / "agent-devcontainer"
            dc_dir.mkdir(parents=True)
            dc_cfg = dc_dir / "devcontainer.json"
            dc_gi = dc_dir / ".gitignore"
            dc_cfg.write_text("{}\n", encoding="utf-8")
            dc_gi.write_text("*\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(repo), "init"], capture_output=True, check=True)
            subprocess.run(["git", "-C", str(repo), "add", "."], capture_output=True, check=True)

            # .devcontainer/agent-devcontainer/** is editable even when tracked in git
            for target in (dc_cfg, dc_gi):
                res = guard.evaluate_hook({
                    "conversationId": "conv-1",
                    "cwd": str(repo),
                    "toolCall": {"name": "write_file", "args": {"TargetFile": str(target)}},
                })
                self.assertEqual(res["decision"], "allow", target)

        # ssh and docker exec are allowed
        for cmd in (
            "ssh devcontainer-orchestrator ls",
            "docker exec dev-engine env",
            "python scripts/install.py",
            "install-antigravity --help",
        ):
            res = guard.evaluate_hook({
                "conversationId": "conv-1",
                "toolCall": {"name": "run_command", "args": {"CommandLine": cmd}},
            })
            self.assertEqual(res["decision"], "allow", cmd)

        # Foreign secret tokens removed from Layer A (moved to Layer B)
        for path in (
            "/run/devcontainer-orchestrator/orchestrator.sock",
            "/tmp/agent-devcontainers-tokens/tok",
            "/tmp/container_signing/key",
            "/tmp/agent.env",
        ):
            res = guard.evaluate_hook({
                "conversationId": "conv-1",
                "toolCall": {"name": "read_file", "args": {"Path": path}},
            })
            self.assertEqual(res["decision"], "allow", path)

        res_lt = guard.evaluate_hook({
            "conversationId": "conv-1",
            "toolCall": {"name": "call_mcp_tool", "args": {"ToolName": "mcp_custom_op", "Arguments": {"lease_token": "abc"}}},
        })
        self.assertEqual(res_lt["decision"], "allow")

        # Generic secrets stay denied; .env.example stays allowed
        for secret_path in ("~/.ssh/id_rsa", ".env", "tls.key", "cert.pem"):
            res = guard.evaluate_hook({
                "conversationId": "conv-1",
                "toolCall": {"name": "read_file", "args": {"Path": secret_path}},
            })
            self.assertEqual(res["decision"], "deny", secret_path)

        res_ex = guard.evaluate_hook({
            "conversationId": "conv-1",
            "toolCall": {"name": "write_file", "args": {"TargetFile": ".env.example"}},
        })
        self.assertEqual(res_ex["decision"], "allow")

    def test_guard_layer_a_delivery_gate_home_and_trust_cli(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            dg_home = Path(tmp) / "dg-home"
            state_dir = dg_home / "state"
            ws_file = state_dir / "custom-ws" / "src.py"
            lock_file = dg_home / "apps.lock.json"

            with mock.patch.dict(
                os.environ,
                {"DELIVERY_GATE_HOME": str(dg_home), "PR_GATE_STATE_DIR": str(state_dir)},
            ):
                # Without project config (has_cfg=False), all $DELIVERY_GATE_HOME/** and $PR_GATE_STATE_DIR/** writes -> denied
                for target_file in (lock_file, ws_file):
                    d1 = guard.evaluate_hook({
                        "conversationId": "conv-1",
                        "toolCall": {"name": "write_file", "args": {"TargetFile": str(target_file)}},
                    })
                    self.assertEqual(d1["decision"], "deny", target_file)

                # Trust-mutating CLI commands -> force_ask
                for cmd in (
                    "delivery-gate setup --source owner/private-presets",
                    "delivery-gate setup --preset-file ./p.json --source owner/private-presets",
                    "delivery-gate app source add owner/repo",
                    "delivery-gate app install starter",
                    "delivery-gate app update",
                    "delivery-gate app remove starter",
                    "delivery-gate app register ./my-app --confirm-owner",
                    "delivery-gate preset import ./p.json",
                    "delivery-gate preset update official/strict-code-gates",
                    "delivery-gate preset --preset-file ./p.json update",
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
                        "args": {"CommandLine": 'bash -c "delivery-gate app install starter"'},
                    },
                })
                self.assertEqual(res_wrap["decision"], "force_ask")

                # swarm workspace=share -> denied when pr_gate_required is active
                repo_with_cfg = Path(tmp) / "repo_cfg"
                (repo_with_cfg / ".delivery-gate").mkdir(parents=True)
                (repo_with_cfg / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")
                res_swarm = guard.evaluate_hook({
                    "conversationId": "conv-1",
                    "cwd": str(repo_with_cfg),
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
                    cmd, 0, json.dumps({"decision": "continue", "reason": "open workspace"}), ""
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

    def test_layer_b_rewrite_translation(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 2}', encoding="utf-8")

            def _run_with_b(b_resp: dict, tool_call: dict) -> dict:
                def fake_dg(cmd, **kwargs):
                    return subprocess.CompletedProcess(cmd, 0, json.dumps(b_resp), "")

                return guard.handle_pre_tool(
                    {"conversationId": "root-1", "cwd": str(repo), "toolCall": tool_call},
                    dg_runner=fake_dg,
                    dg_bin="delivery-gate",
                )

            with mock.patch.dict(os.environ, {"PR_GATE_STATE_DIR": str(Path(tmp) / "state")}):
                # 1. call_mcp_tool rewritten_args wraps under Arguments/arguments
                r_mcp = _run_with_b(
                    {"decision": "rewrite", "rewritten_args": {"session": "root-1"}, "reason": "inject session"},
                    {"name": "call_mcp_tool", "args": {"ToolName": "mcp_demo_op", "Arguments": {"x": 1}}},
                )
                self.assertEqual(r_mcp["decision"], "allow")
                self.assertEqual(r_mcp["overwrite"], {"Arguments": {"x": 1, "session": "root-1"}})

                r_mcp_lower = _run_with_b(
                    {"action": "rewrite", "rewritten_args": {"session": "root-1"}},
                    {"name": "call_mcp_tool", "args": {"tool_name": "mcp_demo_op", "arguments": {"x": 2}}},
                )
                self.assertEqual(r_mcp_lower["decision"], "allow")
                self.assertEqual(r_mcp_lower["overwrite"], {"arguments": {"x": 2, "session": "root-1"}})

                # 2. Direct tool call rewritten_args
                target_py = str(repo / "a.py")
                r_direct = _run_with_b(
                    {"action": "rewrite", "rewritten_args": {"extra": "val"}},
                    {"name": "write_file", "args": {"TargetFile": target_py}},
                )
                self.assertEqual(r_direct["decision"], "allow")
                self.assertEqual(r_direct["overwrite"], {"TargetFile": target_py, "extra": "val"})

                # 3. rewritten_command preserves original command key
                for key in ("CommandLine", "commandLine", "command", "cmd"):
                    r_cmd = _run_with_b(
                        {"decision": "rewrite", "rewritten_command": "demo --session root-1"},
                        {"name": "run_command", "args": {key: "demo"}},
                    )
                    self.assertEqual(r_cmd["decision"], "allow", key)
                    self.assertEqual(r_cmd["overwrite"], {key: "demo --session root-1"}, key)

                # 4. Combined rewritten_args + rewritten_command
                r_both = _run_with_b(
                    {
                        "decision": "rewrite",
                        "rewritten_args": {"WaitMsBeforeAsync": 5000},
                        "rewritten_command": "demo --session root-1",
                    },
                    {"name": "run_command", "args": {"CommandLine": "demo"}},
                )
                self.assertEqual(r_both["decision"], "allow")
                self.assertEqual(
                    r_both["overwrite"],
                    {"CommandLine": "demo --session root-1", "WaitMsBeforeAsync": 5000},
                )

                # 5. Layer A force_ask + Layer B rewrite keeps force_ask and preserves overwrite
                r_ask = _run_with_b(
                    {"decision": "rewrite", "rewritten_command": "delivery-gate app install starter --yes"},
                    {"name": "run_command", "args": {"CommandLine": "delivery-gate app install starter"}},
                )
                self.assertEqual(r_ask["decision"], "force_ask")
                self.assertEqual(
                    r_ask["overwrite"],
                    {"CommandLine": "delivery-gate app install starter --yes"},
                )

    def test_layer_a_delegates_dgh_writes_when_has_cfg_true(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            dg_home = tmp_path / "dg-home"
            state_dir = tmp_path / "dg-state"
            repo = tmp_path / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")

            calls: list[dict] = []

            def fake_dg(cmd, **kwargs):
                calls.append(json.loads(kwargs["input"]))
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"decision": "allow"}), "")

            ws_target = state_dir / "ws-1" / "src.py"
            with mock.patch.dict(
                os.environ,
                {"DELIVERY_GATE_HOME": str(dg_home), "PR_GATE_STATE_DIR": str(state_dir)},
            ):
                res = guard.handle_pre_tool(
                    {
                        "conversationId": "conv-1",
                        "cwd": str(repo),
                        "toolCall": {"name": "write_file", "args": {"TargetFile": str(ws_target)}},
                    },
                    dg_runner=fake_dg,
                    dg_bin="delivery-gate",
                )
                self.assertEqual(res["decision"], "allow")
                self.assertEqual(len(calls), 1)
                self.assertEqual(calls[0]["project_root"], str(repo))

                # Generic secrets and plugin path remain blocked in Layer A even when has_cfg=True
                res_sec = guard.handle_pre_tool(
                    {
                        "conversationId": "conv-1",
                        "cwd": str(repo),
                        "toolCall": {"name": "read_file", "args": {"Path": "~/.ssh/id_rsa"}},
                    },
                    dg_runner=fake_dg,
                    dg_bin="delivery-gate",
                )
                self.assertEqual(res_sec["decision"], "deny")

    def test_tamper_detected_and_blocked_infra_recovery_hints(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")

            with mock.patch.object(guard, "resolve_delivery_gate_bin", return_value=None):
                res_missing = guard.handle_pre_tool(
                    {
                        "conversationId": "conv-1",
                        "cwd": str(repo),
                        "toolCall": {"name": "write_file", "args": {"TargetFile": str(repo / "a.py")}},
                    },
                    dg_bin=None,
                )
            self.assertEqual(res_missing["decision"], "deny")
            self.assertIn("BLOCKED_INFRA", res_missing["reason"])
            self.assertIn("delivery-gate setup", res_missing["reason"])

            def fake_tamper(cmd, **kwargs):
                return subprocess.CompletedProcess(cmd, 1, "", "TAMPER_DETECTED: sha256 mismatch")

            res_tamper = guard.handle_pre_tool(
                {
                    "conversationId": "conv-1",
                    "cwd": str(repo),
                    "toolCall": {"name": "write_file", "args": {"TargetFile": str(repo / "a.py")}},
                },
                dg_runner=fake_tamper,
                dg_bin="delivery-gate",
            )
            self.assertEqual(res_tamper["decision"], "deny")
            self.assertIn("TAMPER_DETECTED", res_tamper["reason"])
            self.assertIn("delivery-gate app update", res_tamper["reason"])
            self.assertIn("delivery-gate app register", res_tamper["reason"])
            self.assertIn("delivery-gate preset update", res_tamper["reason"])

    def test_harness_install_prunes_legacy_files(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            target = tmp_path / "plugin"
            for rel in (
                "core/old.py",
                "adapters/old.py",
                "hooks/old.py",
                "mcp/old.py",
                "skills/slot-delivery/scripts/deliver.py",
            ):
                p = target / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text("# legacy\n", encoding="utf-8")

            app = antigravity_app.AntigravityApp()
            res = app.harness_install({
                "target_dir": str(target),
                "delivery_gate_bin": "delivery-gate",
                "os_name": "linux",
            })
            self.assertTrue(res["ok"])
            self.assertTrue(res["pruned"])
            for legacy_dir in ("core", "adapters", "hooks", "mcp"):
                self.assertFalse((target / legacy_dir).exists())
            self.assertFalse((target / "skills" / "slot-delivery" / "scripts" / "deliver.py").exists())

    def test_harness_sync_rules_projection_markers_and_symlinks(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            repo.mkdir()
            rules_dir = repo / ".agents" / "rules"
            skills_dir = repo / ".agents" / "skills"
            rules_dir.mkdir(parents=True)
            (rules_dir / "custom.md").write_text("# user rule\n", encoding="utf-8")
            (rules_dir / "dg-manual.md").write_text("# user dg rule without marker\n", encoding="utf-8")

            app = antigravity_app.AntigravityApp()
            res = app.harness_sync_rules({
                "project_root": str(repo),
                "apps": [
                    {"app": "alpha", "agents_md": "# Alpha\n\nUse alpha.", "skill_md": "---\nname: alpha\n---\n\nSteps."},
                    {"app": "beta", "agents_md": "# Beta\n\nUse beta."},
                ],
            })
            self.assertTrue(res["ok"])
            alpha_rule = (rules_dir / "dg-alpha.md").read_text(encoding="utf-8")
            self.assertTrue(alpha_rule.startswith("---\ntrigger: always_on\n---\n"))
            self.assertIn("<!-- delivery-gate:managed app=alpha -->", alpha_rule)
            self.assertIn("Use alpha.", alpha_rule)

            alpha_skill = (skills_dir / "dg-alpha" / "SKILL.md").read_text(encoding="utf-8")
            self.assertTrue(alpha_skill.startswith("---\nname: alpha\n---"))
            self.assertIn("<!-- delivery-gate:managed app=alpha -->", alpha_skill)

            # Unmanaged dg-* file cannot be overwritten
            with self.assertRaises(PermissionError):
                app.harness_sync_rules({
                    "project_root": str(repo),
                    "apps": [{"app": "manual", "agents_md": "# Overwrite attempt"}],
                })

            # Removing alpha from apps prunes only managed dg-alpha files, keeping custom.md & unmanaged dg-manual.md
            res2 = app.harness_sync_rules({
                "project_root": str(repo),
                "apps": [{"app": "beta", "agents_md": "# Beta\n\nUse beta."}],
            })
            self.assertFalse((rules_dir / "dg-alpha.md").exists())
            self.assertFalse((skills_dir / "dg-alpha").exists())
            self.assertTrue((rules_dir / "dg-beta.md").is_file())
            self.assertTrue((rules_dir / "custom.md").is_file())
            self.assertTrue((rules_dir / "dg-manual.md").is_file())
            self.assertIn(".agents/rules/dg-alpha.md", res2["removed"])
            self.assertIn(".agents/rules/dg-alpha.md", res2["pruned"])

            # Symlink target is refused
            sym_path = rules_dir / "dg-sym.md"
            try:
                sym_path.symlink_to(rules_dir / "custom.md")
            except OSError:
                pass
            else:
                with self.assertRaises(PermissionError):
                    app.harness_sync_rules({
                        "project_root": str(repo),
                        "apps": [{"app": "sym", "agents_md": "# Sym"}],
                    })

    def test_bundle_agents_and_skills_v3_contract(self) -> None:
        agents_text = (_APP_DIR / "bundle" / "rules" / "AGENTS.md").read_text(encoding="utf-8")
        for req in (".delivery-gate/", "gate_config_get", "delivery-gate config get --resolved", "gate_merge", "confirm_owner", "delivery-gate <PR> --merge", "delivery-gate --help", "delivery-gate app list"):
            self.assertIn(req, agents_text)
        for dropped in ("600", "24576", "1500", "61440", "worktrees", "ASD-STE100", "Layer A", "Layer B", "Stop"):
            self.assertNotIn(dropped, agents_text)

        for skill_name in ("project-onboarding", "slot-delivery"):
            sk_text = (_APP_DIR / "bundle" / "skills" / skill_name / "SKILL.md").read_text(encoding="utf-8")
            self.assertIn("version: 3", sk_text)
            for dropped in ("gates.size", "gates.reviewers", "600", "24576", "1500", "61440"):
                self.assertNotIn(dropped, sk_text)

    def test_zero_foreign_domain_tokens_in_antigravity(self) -> None:
        forbidden = (
            "agent-devcontainers-orchestrator",
            "agent_devcontainers_orchestrator",
            "local-worktree",
            "local_worktree",
            "devcontainer-orchestrator",
            "dev-engine",
            ".devcontainer/agent-devcontainer",
            "agent-mcp",
            "self-review",
            "auto-review",
            "check-run",
            "human-approval",
            "executors",
            ".handbook",
            ".github/workflows",
            "deliver.py",
            "linear",
            "github",
        )
        repo_url_re = re.compile(r"(?:https://)?github\.com/hanzhad/[^\s\"')]+")
        self_test = Path(__file__).resolve()
        for file_path in sorted(_APP_DIR.rglob("*")):
            if not file_path.is_file() or "__pycache__" in file_path.parts or file_path == self_test:
                continue
            if file_path.suffix in (".svg", ".pyc"):
                continue
            text = repo_url_re.sub("", file_path.read_text(encoding="utf-8")).lower()
            for tok in forbidden:
                self.assertNotIn(tok, text, f"{tok!r} found in {file_path.relative_to(_APP_DIR)}")

    def test_hooks_and_guard_invoke_subagent_and_coordinator_tools(self) -> None:
        hooks_cfg = json.loads((_APP_DIR / "bundle" / "hooks.json").read_text(encoding="utf-8"))
        matcher = hooks_cfg["pr-gate-guard"]["PreToolUse"][0]["matcher"]
        self.assertIn("invoke_subagent", matcher.split("|"))

        mf = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(mf["guard"]["coordinator_blocked_tools"], [])
        self.assertEqual(
            mf["guard"]["mutating_tools"],
            [
                "write_file",
                "edit_file",
                "write_to_file",
                "replace_file_content",
                "multi_replace_file_content",
                "delete_file",
                "move_file",
                "create_file",
                "notebook_edit",
            ],
        )

        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")
            for ws in ("branch", "share"):
                res = guard.evaluate_hook({
                    "conversationId": "conv-1",
                    "cwd": str(repo),
                    "toolCall": {
                        "name": "invoke_subagent",
                        "args": {"TypeName": "self", "Role": "Worker", "Prompt": "work", "Workspace": ws},
                    },
                })
                self.assertEqual(res["decision"], "deny", ws)

        for args in (
            {"TypeName": "self", "Role": "Worker", "Prompt": "work", "Workspace": "inherit"},
            {"TypeName": "self", "Role": "Worker", "Prompt": "work"},
        ):
            res = guard.evaluate_hook({
                "conversationId": "conv-1",
                "toolCall": {"name": "invoke_subagent", "args": args},
            })
            self.assertEqual(res["decision"], "allow", args)

    def test_fr03_coordinator_artifact_writes_allowed_and_repo_writes_denied(self) -> None:
        mf = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        cbt = set(mf["guard"]["coordinator_blocked_tools"])
        mut = set(mf["guard"]["mutating_tools"])

        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")
            writable_root = tmp_path / "worktree"
            writable_root.mkdir()

            brain = tmp_path / "brain"
            root_tp = brain / "coord-1" / ".system_generated" / "logs" / "transcript.jsonl"
            root_tp.parent.mkdir(parents=True)
            root_tp.write_text(json.dumps({"step_index": 0, "source": "USER_EXPLICIT"}) + "\n", encoding="utf-8")

            layer_b_calls: list[dict] = []

            def fake_layer_b(cmd, **kwargs):
                req = json.loads(kwargs["input"])
                layer_b_calls.append(req)
                tc = req["toolCall"]
                tname = tc["name"]
                targs = tc.get("args") or {}
                raw_path = str(targs.get("TargetFile") or targs.get("Path") or "")
                expanded = str(Path(raw_path).expanduser())
                in_repo = expanded.startswith(str(repo)) or expanded.startswith(str(writable_root))
                if req.get("is_coordinator") and tname in cbt:
                    out = {"decision": "deny", "reason": f"coordinator blocked tool {tname}"}
                elif req.get("is_coordinator") and tname in mut and in_repo:
                    out = {"decision": "deny", "reason": "coordinator cannot edit project_root or writable_roots"}
                else:
                    out = {"decision": "allow"}
                return subprocess.CompletedProcess(cmd, 0, json.dumps(out), "")

            artifact = "~/.gemini/antigravity/brain/task/implementation_plan.md"
            with mock.patch.dict(os.environ, {"PR_GATE_STATE_DIR": str(tmp_path / "state")}):
                # Outside project_root/writable_roots (no repo cwd) -> allowed
                for tool, key in (("write_file", "TargetFile"), ("edit_file", "Path"), ("create_file", "TargetFile")):
                    res = guard.handle_pre_tool(
                        {
                            "conversationId": "coord-1",
                            "transcriptPath": str(root_tp),
                            "toolCall": {"name": tool, "args": {key: artifact}},
                        },
                        dg_bin=None,
                    )
                    self.assertEqual(res["decision"], "allow", (tool, "no-cwd"))

                # Outside project_root/writable_roots with repo cwd -> Layer A passes through and Layer B allows
                for tool, key in (("write_file", "TargetFile"), ("edit_file", "Path"), ("create_file", "TargetFile")):
                    layer_b_calls.clear()
                    res = guard.handle_pre_tool(
                        {
                            "conversationId": "coord-1",
                            "transcriptPath": str(root_tp),
                            "cwd": str(repo),
                            "toolCall": {"name": tool, "args": {key: artifact}},
                        },
                        dg_runner=fake_layer_b,
                        dg_bin="delivery-gate",
                    )
                    self.assertEqual(len(layer_b_calls), 1, tool)
                    self.assertTrue(layer_b_calls[0]["is_coordinator"], tool)
                    self.assertEqual(res["decision"], "allow", (tool, "with-cwd"))

                # Inside project_root or writable_roots -> still denied
                for target_dir in (repo, writable_root):
                    for tool, key in (("write_file", "TargetFile"), ("edit_file", "Path"), ("create_file", "TargetFile")):
                        res = guard.handle_pre_tool(
                            {
                                "conversationId": "coord-1",
                                "transcriptPath": str(root_tp),
                                "cwd": str(repo),
                                "toolCall": {"name": tool, "args": {key: str(target_dir / "src" / "app.py")}},
                            },
                            dg_runner=fake_layer_b,
                            dg_bin="delivery-gate",
                        )
                        self.assertEqual(res["decision"], "deny", (tool, target_dir))

    def test_fr01_hooks_matcher_and_delivery_gate_secret_read_protection(self) -> None:
        hooks_cfg = json.loads((_APP_DIR / "bundle" / "hooks.json").read_text(encoding="utf-8"))
        matcher = hooks_cfg["pr-gate-guard"]["PreToolUse"][0]["matcher"]
        matcher_tokens = matcher.split("|")
        for read_tool in ("read_file", "view_file", "grep_search", "find_by_name", "list_dir"):
            self.assertIn(read_tool, matcher_tokens)
        self.assertNotIn("slot_", matcher)

        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")
            (repo / ".delivery-gate" / ".env").write_text("SECRET=1\n", encoding="utf-8")
            (repo / ".delivery-gate" / ".gitignore").write_text("*\n.env\n", encoding="utf-8")
            (repo / ".gitignore").write_text("*.pyc\n", encoding="utf-8")
            (repo / "core").mkdir()
            (repo / "core" / "sample.py").write_text("# sample\n", encoding="utf-8")

            layer_b_calls: list[dict] = []

            def allow_dg(cmd, **kwargs):
                layer_b_calls.append(json.loads(kwargs["input"]))
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"decision": "allow"}), "")

            blocked_reads = [
                {"name": "read_file", "args": {"Path": str(repo / ".delivery-gate" / ".env")}},
                {"name": "read_file", "args": {"TargetFile": str(repo / ".delivery-gate" / ".gitignore")}},
                {"name": "read_file", "args": {"Path": ".delivery-gate/.env"}},
                {"name": "read_file", "args": {"Path": ".delivery-gate/.gitignore"}},
                {"name": "view_file", "args": {"AbsolutePath": str(repo / ".delivery-gate" / ".env")}},
                {"name": "view_file", "args": {"AbsolutePath": str(repo / ".delivery-gate" / ".gitignore")}},
                {"name": "grep_search", "args": {"SearchPath": str(repo / ".delivery-gate" / ".env"), "Query": "SECRET"}},
                {"name": "grep_search", "args": {"SearchPath": str(repo / ".delivery-gate" / ".gitignore"), "Query": "env"}},
                {"name": "grep_search", "args": {"SearchPath": str(repo), "Query": "SECRET", "Includes": [".delivery-gate/.env"]}},
                {"name": "grep_search", "args": {"SearchPath": str(repo), "Query": "env", "Includes": [".delivery-gate/.gitignore"]}},
                {"name": "find_by_name", "args": {"SearchDirectory": str(repo / ".delivery-gate"), "Pattern": "*"}},
                {"name": "find_by_name", "args": {"SearchDirectory": ".delivery-gate", "Pattern": ".env"}},
                {"name": "list_dir", "args": {"DirectoryPath": str(repo / ".delivery-gate")}},
                {"name": "list_dir", "args": {"DirectoryPath": ".delivery-gate"}},
            ]
            with mock.patch.dict(os.environ, {"PR_GATE_STATE_DIR": str(tmp_path / "state")}):
                for tc in blocked_reads:
                    layer_b_calls.clear()
                    res = guard.handle_pre_tool(
                        {"conversationId": "conv-1", "cwd": str(repo), "toolCall": tc},
                        dg_runner=allow_dg,
                        dg_bin="delivery-gate",
                    )
                    self.assertEqual(res["decision"], "deny", tc)
                    self.assertEqual(layer_b_calls, [], f"Layer A should block {tc} before Layer B")

                allowed_reads = [
                    {"name": "read_file", "args": {"Path": str(repo / ".delivery-gate" / "config.json")}},
                    {"name": "view_file", "args": {"AbsolutePath": str(repo / ".delivery-gate" / "config.json")}},
                    {"name": "read_file", "args": {"Path": str(repo / ".gitignore")}},
                    {"name": "view_file", "args": {"AbsolutePath": str(repo / ".gitignore")}},
                    {"name": "grep_search", "args": {"Query": ".delivery-gate/.env", "SearchPath": "core/"}},
                    {"name": "grep_search", "args": {"Query": ".delivery-gate/.gitignore", "SearchPath": str(repo / "core")}},
                ]
                for tc in allowed_reads:
                    res = guard.handle_pre_tool(
                        {"conversationId": "conv-1", "cwd": str(repo), "toolCall": tc},
                        dg_runner=allow_dg,
                        dg_bin="delivery-gate",
                    )
                    self.assertEqual(res["decision"], "allow", tc)

    def test_fr13_swarm_and_invoke_subagent_delegate_to_layer_b_when_has_cfg(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")
            unrelated = tmp_path / "unrelated"
            unrelated.mkdir()

            calls: list[dict] = []

            def deny_dg(cmd, **kwargs):
                calls.append(json.loads(kwargs["input"]))
                return subprocess.CompletedProcess(
                    cmd, 0, json.dumps({"decision": "deny", "reason": "missing task spec"}), ""
                )

            def allow_dg(cmd, **kwargs):
                calls.append(json.loads(kwargs["input"]))
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"decision": "allow"}), "")

            with mock.patch.dict(os.environ, {"PR_GATE_STATE_DIR": str(tmp_path / "state")}):
                # Layer A still denies workspace share/branch without reaching Layer B
                for ws in ("share", "branch"):
                    for tc in (
                        {"name": "swarm", "args": {"action": "add", "workspace": ws, "brief": "work"}},
                        {"name": "invoke_subagent", "args": {"TypeName": "self", "Role": "Worker", "Prompt": "work", "Workspace": ws}},
                    ):
                        calls.clear()
                        res = guard.handle_pre_tool(
                            {"conversationId": "conv-1", "cwd": str(repo), "toolCall": tc},
                            dg_runner=allow_dg,
                            dg_bin="delivery-gate",
                        )
                        self.assertEqual(res["decision"], "deny", (ws, tc["name"]))
                        self.assertEqual(calls, [], (ws, tc["name"]))

                # When has_cfg=True, invoke_subagent and swarm(action="add") delegate to Layer B
                for tc in (
                    {"name": "invoke_subagent", "args": {"TypeName": "self", "Role": "Worker", "Prompt": "work"}},
                    {"name": "invoke_subagent", "args": {"TypeName": "self", "Role": "Worker", "Prompt": "work", "Workspace": "inherit"}},
                    {"name": "swarm", "args": {"action": "add", "brief": "work"}},
                    {"name": "swarm", "args": {"action": "add", "workspace": "inherit", "brief": "work"}},
                ):
                    calls.clear()
                    res_deny = guard.handle_pre_tool(
                        {"conversationId": "conv-1", "cwd": str(repo), "toolCall": tc},
                        dg_runner=deny_dg,
                        dg_bin="delivery-gate",
                    )
                    self.assertEqual(res_deny["decision"], "deny", tc)
                    self.assertIn("missing task spec", res_deny["reason"])
                    self.assertEqual(len(calls), 1, tc)
                    self.assertEqual(calls[0]["project_root"], str(repo))

                    calls.clear()
                    res_allow = guard.handle_pre_tool(
                        {"conversationId": "conv-1", "cwd": str(repo), "toolCall": tc},
                        dg_runner=allow_dg,
                        dg_bin="delivery-gate",
                    )
                    self.assertEqual(res_allow["decision"], "allow", tc)
                    self.assertEqual(len(calls), 1, tc)

                # When has_cfg=False, both still return allow without calling Layer B
                for tc in (
                    {"name": "invoke_subagent", "args": {"TypeName": "self", "Role": "Worker", "Prompt": "work", "Workspace": "inherit"}},
                    {"name": "swarm", "args": {"action": "add", "workspace": "inherit", "brief": "work"}},
                ):
                    calls.clear()
                    res_no_cfg = guard.handle_pre_tool(
                        {"conversationId": "conv-1", "cwd": str(unrelated), "toolCall": tc},
                        dg_runner=deny_dg,
                        dg_bin="delivery-gate",
                    )
                    self.assertEqual(res_no_cfg["decision"], "allow", tc)
                    self.assertEqual(calls, [], tc)

    def test_fail_closed_layer_b_and_stop_scoping(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            repo = tmp_path / "repo"
            (repo / ".delivery-gate").mkdir(parents=True)
            (repo / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")
            unrelated = tmp_path / "unrelated"
            unrelated.mkdir()

            mutating_calls = [
                {"name": "write_file", "args": {"TargetFile": str(repo / "a.py")}},
                {"name": "edit_file", "args": {"Path": str(repo / "a.py")}},
                {"name": "delete_file", "args": {"TargetFile": str(repo / "a.py")}},
                {"name": "move_file", "args": {"source": str(repo / "a.py"), "dest": str(repo / "b.py")}},
                {"name": "create_file", "args": {"TargetFile": str(repo / "c.py")}},
                {"name": "notebook_edit", "args": {"Path": str(repo / "n.ipynb")}},
                {"name": "run_command", "args": {"CommandLine": "rm a.py"}},
            ]

            def failing_dg(cmd, **kwargs):
                return subprocess.CompletedProcess(cmd, 1, "", "boom")

            # Missing dg_bin with has_cfg=True -> mutating tools deny, handle_stop returns "continue"
            with mock.patch.object(guard, "resolve_delivery_gate_bin", return_value=None):
                for tc in mutating_calls:
                    res = guard.handle_pre_tool(
                        {"conversationId": "conv-1", "cwd": str(repo), "toolCall": tc},
                        dg_bin=None,
                    )
                    self.assertEqual(res["decision"], "deny", tc)
                stop_missing = guard.handle_stop(
                    {"conversationId": "conv-1", "cwd": str(repo)},
                    dg_bin=None,
                )
                self.assertEqual(stop_missing.get("decision"), "continue")

                # Unrelated repo (has_cfg=False) does not loop infinitely
                stop_unrelated_missing = guard.handle_stop(
                    {"conversationId": "conv-1", "cwd": str(unrelated)},
                    dg_bin=None,
                )
                self.assertNotEqual(stop_unrelated_missing.get("decision"), "continue")

            # Layer B error with has_cfg=True -> mutating tools deny, handle_stop returns "continue"
            for tc in mutating_calls:
                res = guard.handle_pre_tool(
                    {"conversationId": "conv-1", "cwd": str(repo), "toolCall": tc},
                    dg_runner=failing_dg,
                    dg_bin="delivery-gate",
                )
                self.assertEqual(res["decision"], "deny", tc)

            stop_err = guard.handle_stop(
                {"conversationId": "conv-1", "cwd": str(repo)},
                dg_runner=failing_dg,
                dg_bin="delivery-gate",
            )
            self.assertEqual(stop_err.get("decision"), "continue")

            # Layer B error with has_cfg=False does not loop infinitely
            stop_unrelated_err = guard.handle_stop(
                {"conversationId": "conv-1", "cwd": str(unrelated)},
                dg_runner=failing_dg,
                dg_bin="delivery-gate",
            )
            self.assertNotEqual(stop_unrelated_err.get("decision"), "continue")

    def test_harness_check_verifies_guard_and_delivery_gate_binaries(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            target = tmp_path / "plugin"
            dg_bin = tmp_path / "bin" / "delivery-gate"
            guard_bin = tmp_path / "apps" / "antigravity" / "guard"
            dg_bin.parent.mkdir(parents=True)
            guard_bin.parent.mkdir(parents=True)
            dg_bin.write_bytes(b"bin")
            guard_bin.write_bytes(b"bin")

            app = antigravity_app.AntigravityApp()
            params = {
                "target_dir": str(target),
                "delivery_gate_bin": str(dg_bin),
                "guard_bin": str(guard_bin),
                "os_name": "linux",
            }
            app.harness_install(params)
            self.assertTrue(app.harness_check(params)["ok"])

            guard_bin.unlink()
            chk_no_guard = app.harness_check(params)
            self.assertFalse(chk_no_guard["ok"])
            self.assertTrue(chk_no_guard["missing"])

            guard_bin.write_bytes(b"bin")
            dg_bin.unlink()
            chk_no_dg = app.harness_check(params)
            self.assertFalse(chk_no_dg["ok"])
            self.assertTrue(chk_no_dg["missing"])

    def test_antigravity_v3_surface_cleanup_and_version(self) -> None:
        self.assertEqual(antigravity_app.AntigravityApp.version, "0.3.0")
        self.assertFalse(hasattr(antigravity_app.AntigravityApp, "guard_eval"))

        app = antigravity_app.AntigravityApp()
        frames = [
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "antigravity"}},
            {"api_version": 1, "id": 2, "method": "guard.eval", "params": {"tool_name": "write_file", "args": {}}},
        ]
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
        resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
        self.assertTrue(resps[0]["ok"])
        self.assertEqual(resps[0]["result"]["version"], "0.3.0")
        self.assertFalse(resps[1]["ok"])
        self.assertEqual(resps[1]["error"]["code"], "METHOD_NOT_FOUND")

        guard_src = (_APP_DIR / "guard.py").read_text(encoding="utf-8")
        self.assertNotIn("gate_app_list", guard_src)
        self.assertNotIn("diff_check", guard_src)

        skill_md = (_APP_DIR / "bundle" / "skills" / "slot-delivery" / "SKILL.md").read_text(encoding="utf-8")
        self.assertNotIn("diff-budget", skill_md.lower())

    def test_run_dg_guard_default_timeout_and_env_clamping(self) -> None:
        seen_timeouts: list[int] = []

        def fake_runner(cmd, **kwargs):
            seen_timeouts.append(kwargs["timeout"])
            return subprocess.CompletedProcess(cmd, 0, '{"decision": "allow"}', "")

        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("DELIVERY_GATE_GUARD_TIMEOUT", None)
            guard._run_dg_guard("delivery-gate", "pre-tool", {}, runner=fake_runner)
            self.assertEqual(seen_timeouts[-1], 30)

        for raw, expected in (("45", 45), ("1", 5), ("999", 120), ("not-a-number", 30)):
            with mock.patch.dict(os.environ, {"DELIVERY_GATE_GUARD_TIMEOUT": raw}, clear=False):
                guard._run_dg_guard("delivery-gate", "pre-tool", {}, runner=fake_runner)
                self.assertEqual(seen_timeouts[-1], expected, raw)

    def test_a16_workspace_share_branch_denied_only_when_pr_gate_required(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            unrelated = tmp_path / "unrelated"
            unrelated.mkdir()
            repo_off = tmp_path / "repo_off"
            (repo_off / ".delivery-gate").mkdir(parents=True)
            (repo_off / ".delivery-gate" / "config.json").write_text(
                '{"version": 3, "pr_gate_required": false}', encoding="utf-8"
            )
            repo_on = tmp_path / "repo_on"
            (repo_on / ".delivery-gate").mkdir(parents=True)
            (repo_on / ".delivery-gate" / "config.json").write_text(
                '{"version": 3, "pr_gate_required": true}', encoding="utf-8"
            )

            calls: list[dict] = []

            def allow_dg(cmd, **kwargs):
                calls.append(json.loads(kwargs["input"]))
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"decision": "allow"}), "")

            with mock.patch.dict(os.environ, {"PR_GATE_STATE_DIR": str(tmp_path / "state")}):
                for ws in ("share", "branch"):
                    for tc in (
                        {"name": "swarm", "args": {"action": "add", "workspace": ws, "brief": "work"}},
                        {"name": "invoke_subagent", "args": {"TypeName": "self", "Role": "Worker", "Prompt": "work", "Workspace": ws}},
                    ):
                        # No config -> allow without Layer B
                        calls.clear()
                        res_none = guard.handle_pre_tool(
                            {"conversationId": "conv-1", "cwd": str(unrelated), "toolCall": tc},
                            dg_runner=allow_dg,
                            dg_bin="delivery-gate",
                        )
                        self.assertEqual(res_none["decision"], "allow", (ws, tc["name"], "no_cfg"))
                        self.assertEqual(calls, [])

                        # pr_gate_required: false -> not denied by Layer A
                        calls.clear()
                        res_off = guard.handle_pre_tool(
                            {"conversationId": "conv-1", "cwd": str(repo_off), "toolCall": tc},
                            dg_runner=allow_dg,
                            dg_bin="delivery-gate",
                        )
                        self.assertEqual(res_off["decision"], "allow", (ws, tc["name"], "gate_off"))
                        self.assertEqual(len(calls), 1)

                        # pr_gate_required: true -> denied by Layer A before Layer B
                        calls.clear()
                        res_on = guard.handle_pre_tool(
                            {"conversationId": "conv-1", "cwd": str(repo_on), "toolCall": tc},
                            dg_runner=allow_dg,
                            dg_bin="delivery-gate",
                        )
                        self.assertEqual(res_on["decision"], "deny", (ws, tc["name"], "gate_on"))
                        self.assertEqual(calls, [])


if __name__ == "__main__":
    unittest.main()
