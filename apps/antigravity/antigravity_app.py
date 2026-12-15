"""Antigravity IDE harness installer and guard app (api_version: 1)."""

from __future__ import annotations

import json
import os
import shutil
import sys
from pathlib import Path
from typing import Any, Mapping, Sequence

_APP_DIR = Path(__file__).resolve().parent
_ROOT = _APP_DIR.parents[1]
for _p in (str(_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

import guard as _guard  # noqa: E402
from shared.dg_proto import StdioApp, run_cli  # noqa: E402

STATIC_BUNDLE_FILES = (
    "plugin.json",
    "rules/AGENTS.md",
    "assets/logo.svg",
    "skills/project-onboarding/SKILL.md",
    "skills/slot-delivery/SKILL.md",
    "skills/slot-delivery/scripts/deliver.py",
)
RENDERED_FILES = ("mcp_config.json", "hooks.json")


def _is_windows(os_name: str) -> bool:
    low = os_name.strip().lower()
    if low in ("windows", "nt", "win32", "windows-amd64"):
        return True
    if low in ("linux", "darwin", "macos", "posix", "linux-amd64", "darwin-arm64"):
        return False
    return os.name == "nt"


def _is_path_link(path: Path) -> bool:
    return path.is_symlink() or bool(getattr(path, "is_junction", lambda: False)())


def _bundle_dir() -> Path:
    cands = [
        _APP_DIR / "bundle",
        Path(sys.executable).resolve().parent / "bundle",
    ]
    for cand in cands:
        if cand.is_dir():
            return cand
    raise FileNotFoundError("antigravity bundle directory not found")


def _default_target_dir() -> Path:
    return Path.home() / ".gemini" / "config" / "plugins" / "delivery-gate"


def _resolve_dg_home(env: Mapping[str, str]) -> Path:
    raw = env.get("home_dir") or os.environ.get("DELIVERY_GATE_HOME", "").strip()
    return Path(raw).expanduser() if raw else (Path.home() / ".delivery-gate")


def _resolve_guard_bin(
    params: Mapping[str, Any], env: Mapping[str, str], is_win: bool
) -> str:
    explicit = str(params.get("guard_bin") or "").strip()
    if explicit:
        return explicit
    exe_name = "guard.exe" if is_win else "guard"
    for cand in (
        Path(sys.executable).resolve().parent / exe_name,
        _APP_DIR / exe_name,
    ):
        if cand.is_file():
            return str(cand)
    return str(_resolve_dg_home(env) / "apps" / "antigravity" / exe_name)


def _resolve_dg_bin(
    params: Mapping[str, Any], env: Mapping[str, str], is_win: bool
) -> str:
    explicit = str(params.get("delivery_gate_bin") or "").strip()
    if explicit:
        return explicit
    exe_name = "delivery-gate.exe" if is_win else "delivery-gate"
    return str(_resolve_dg_home(env) / "bin" / exe_name)


def _render_mcp_config(bundle: Path, delivery_gate_bin: str) -> str:
    raw = json.loads((bundle / "mcp_config.json").read_text(encoding="utf-8"))
    for srv in (raw.get("mcpServers") or {}).values():
        if isinstance(srv, dict):
            srv["command"] = delivery_gate_bin
    return json.dumps(raw, indent=2) + "\n"


def _render_hooks_json(bundle: Path, guard_bin: str) -> str:
    raw = json.loads((bundle / "hooks.json").read_text(encoding="utf-8"))
    cmd = f'"{guard_bin}"' if " " in guard_bin else guard_bin
    guard_cfg = raw.get("pr-gate-guard") or {}
    for entry in guard_cfg.get("PreToolUse") or ():
        for hook in entry.get("hooks") or ():
            if isinstance(hook, dict):
                hook["command"] = cmd
    for hook in guard_cfg.get("Stop") or ():
        if isinstance(hook, dict):
            hook["command"] = cmd
    return json.dumps(raw, indent=2) + "\n"


class AntigravityApp(StdioApp):
    name = "antigravity"
    version = "0.1.0"
    provides = ("harness", "guard")

    def __init__(self) -> None:
        super().__init__()
        self.register("harness.install", self.harness_install)
        self.register("harness.check", self.harness_check)
        self.register("harness.uninstall", self.harness_uninstall)
        self.register("guard.eval", self.guard_eval)

    def _target(self, params: Mapping[str, Any]) -> Path:
        raw = params.get("target_dir")
        p = Path(str(raw)).expanduser() if raw else _default_target_dir()
        if _is_path_link(p):
            raise PermissionError(f"symlink disallowed: {p}")
        return p

    def harness_install(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        bundle = _bundle_dir()
        os_name = str(params.get("os_name") or ("windows" if os.name == "nt" else "linux"))
        is_win = _is_windows(os_name)
        dg_bin = _resolve_dg_bin(params, self.env, is_win)
        guard_bin = _resolve_guard_bin(params, self.env, is_win)

        target.mkdir(parents=True, exist_ok=True)
        installed: list[str] = []
        for rel in STATIC_BUNDLE_FILES:
            src = bundle / rel
            dst = target / rel
            if _is_path_link(dst.parent) or _is_path_link(dst):
                raise PermissionError(f"symlink disallowed: {dst}")
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(src, dst)
            installed.append(rel)

        mcp_dst = target / "mcp_config.json"
        if _is_path_link(mcp_dst):
            raise PermissionError(f"symlink disallowed: {mcp_dst}")
        mcp_dst.write_text(_render_mcp_config(bundle, dg_bin), encoding="utf-8")
        installed.append("mcp_config.json")

        hooks_dst = target / "hooks.json"
        if _is_path_link(hooks_dst):
            raise PermissionError(f"symlink disallowed: {hooks_dst}")
        hooks_dst.write_text(_render_hooks_json(bundle, guard_bin), encoding="utf-8")
        installed.append("hooks.json")

        return {
            "ok": True,
            "target_dir": str(target),
            "delivery_gate_bin": dg_bin,
            "guard_bin": guard_bin,
            "files": installed,
        }

    def harness_check(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        bundle = _bundle_dir()
        os_name = str(params.get("os_name") or ("windows" if os.name == "nt" else "linux"))
        is_win = _is_windows(os_name)
        dg_bin = _resolve_dg_bin(params, self.env, is_win)
        guard_bin = _resolve_guard_bin(params, self.env, is_win)

        if not target.is_dir():
            return {
                "ok": False,
                "installed": False,
                "target_dir": str(target),
                "missing": [*STATIC_BUNDLE_FILES, *RENDERED_FILES],
                "drifted": [],
            }

        missing: list[str] = []
        drifted: list[str] = []
        for rel in STATIC_BUNDLE_FILES:
            dst = target / rel
            if not dst.is_file():
                missing.append(rel)
            elif dst.read_bytes() != (bundle / rel).read_bytes():
                drifted.append(rel)

        mcp_dst = target / "mcp_config.json"
        if not mcp_dst.is_file():
            missing.append("mcp_config.json")
        elif mcp_dst.read_text(encoding="utf-8") != _render_mcp_config(bundle, dg_bin):
            drifted.append("mcp_config.json")

        hooks_dst = target / "hooks.json"
        if not hooks_dst.is_file():
            missing.append("hooks.json")
        elif hooks_dst.read_text(encoding="utf-8") != _render_hooks_json(bundle, guard_bin):
            drifted.append("hooks.json")

        ok = not missing and not drifted
        return {
            "ok": ok,
            "installed": True,
            "target_dir": str(target),
            "missing": missing,
            "drifted": drifted,
        }

    def harness_uninstall(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        removed: list[str] = []
        if not target.exists():
            return {"ok": True, "target_dir": str(target), "removed": removed}
        for rel in (*STATIC_BUNDLE_FILES, *RENDERED_FILES):
            dst = target / rel
            if dst.is_file() and not _is_path_link(dst):
                dst.unlink()
                removed.append(rel)
        for d in sorted(
            (p for p in target.rglob("*") if p.is_dir() and not _is_path_link(p)),
            key=lambda p: len(p.parts),
            reverse=True,
        ):
            try:
                d.rmdir()
            except OSError:
                pass
        try:
            target.rmdir()
        except OSError:
            pass
        return {"ok": True, "target_dir": str(target), "removed": removed}

    def guard_eval(self, params: dict[str, Any]) -> dict[str, Any]:
        tool_name = str(params.get("tool_name") or "")
        raw_tokens = params.get("tokens")
        tokens = (
            [str(t) for t in raw_tokens]
            if isinstance(raw_tokens, Sequence) and not isinstance(raw_tokens, (str, bytes))
            else []
        )
        args = params.get("args")
        ctx = params.get("context")
        ctx_map = ctx if isinstance(ctx, Mapping) else {}
        ea = dict(args) if isinstance(args, Mapping) else {"argv": tokens}
        if tokens and "argv" not in ea and "command" not in ea and "CommandLine" not in ea:
            ea["argv"] = tokens
        home_dir, state_dir = _guard._resolve_dg_env()
        if ctx_map.get("home_dir"):
            home_dir = Path(str(ctx_map["home_dir"]))
        if ctx_map.get("state_dir"):
            state_dir = Path(str(ctx_map["state_dir"]))
        res = _guard._eval_layer_a(
            tool_name,
            _guard.normalize_mcp_tool_name(tool_name),
            ea,
            None,
            cwd=str(ctx_map.get("cwd") or "") or None,
            root_sid=str(ctx_map.get("root_session_id") or ctx_map.get("session_id") or ""),
            home_dir=home_dir,
            state_dir=state_dir,
        )
        act = res.get("decision")
        if act == "allow" and not res.get("overwrite"):
            return {"decision": None}
        if act == "force_ask":
            act = "ask"
        elif act == "allow" and res.get("overwrite"):
            act = "rewrite"
        return {
            "decision": {
                "action": act,
                "reason": str(res.get("reason") or ""),
                "rewritten_command": (res.get("overwrite") or {}).get("CommandLine"),
                "rewritten_args": res.get("overwrite"),
            }
        }


def main(argv: list[str] | None = None) -> int:
    return run_cli(AntigravityApp, "delivery-gate antigravity harness app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
