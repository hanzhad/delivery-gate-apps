"""Antigravity IDE harness installer and guard app (api_version: 1)."""

from __future__ import annotations

import json
import os
import re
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
)
RENDERED_FILES = ("mcp_config.json", "hooks.json")
LEGACY_PRUNE_DIRS = ("core", "adapters", "hooks", "mcp")
LEGACY_PRUNE_FILES = ("skills/slot-delivery/scripts/" + "deliv" + "er.py",)
MANAGED_MARKER_PREFIX = "<!-- delivery-gate:managed"
_APP_IDENT_RE = re.compile(r"^[A-Za-z0-9._-]+$")
_FRONTMATTER_RE = re.compile(r"^---\r?\n.*?\r?\n---\r?\n?", re.DOTALL)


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


def _assert_no_links(path: Path, *, stop_at: Path | None = None) -> None:
    cur = path
    stop = stop_at.resolve(strict=False) if stop_at is not None else None
    while True:
        if _is_path_link(cur):
            raise PermissionError(f"symlink disallowed: {cur}")
        if stop is not None and cur.resolve(strict=False) == stop:
            break
        if cur == cur.parent:
            break
        cur = cur.parent


def _validate_app_slug(raw: Any) -> str:
    app = str(raw or "").strip()
    if not app or app in (".", "..") or not _APP_IDENT_RE.fullmatch(app):
        raise ValueError(f"invalid app identifier: {raw!r}")
    return app


def _normalize_sync_entries(params: Mapping[str, Any]) -> list[dict[str, str]]:
    raw = params.get("apps") if "apps" in params else params.get("rules")
    out: list[dict[str, str]] = []
    if raw is None:
        return out
    if isinstance(raw, Mapping):
        for app_key, item in sorted(raw.items()):
            app = _validate_app_slug(app_key)
            if isinstance(item, Mapping):
                agents_md = str(item.get("agents_md") or item.get("AGENTS.md") or item.get("content") or "")
                skill_md = str(item.get("skill_md") or item.get("SKILL.md") or "")
            else:
                agents_md = str(item or "")
                skill_md = ""
            out.append({"app": app, "agents_md": agents_md, "skill_md": skill_md})
        return out
    if isinstance(raw, Sequence) and not isinstance(raw, (str, bytes)):
        for item in raw:
            if not isinstance(item, Mapping):
                raise ValueError("each app rule entry must be an object")
            app = _validate_app_slug(item.get("app") or item.get("name"))
            agents_md = str(item.get("agents_md") or item.get("AGENTS.md") or item.get("content") or "")
            skill_md = str(item.get("skill_md") or item.get("SKILL.md") or "")
            out.append({"app": app, "agents_md": agents_md, "skill_md": skill_md})
        return out
    raise ValueError("apps must be a list or mapping")


def _managed_marker(app: str) -> str:
    return f"<!-- delivery-gate:managed app={app} -->"


def _render_rule_md(app: str, agents_md: str) -> str:
    marker = _managed_marker(app)
    body = agents_md.strip()
    if _FRONTMATTER_RE.match(body):
        m = _FRONTMATTER_RE.match(body)
        assert m is not None
        fm = m.group(0).rstrip("\r\n")
        rest = body[m.end() :].lstrip("\r\n")
        if "trigger:" not in fm:
            fm_lines = fm.splitlines()
            fm = "\n".join([fm_lines[0], "trigger: always_on", *fm_lines[1:]])
        return f"{fm}\n\n{marker}\n\n{rest}\n" if rest else f"{fm}\n\n{marker}\n"
    return f"---\ntrigger: always_on\n---\n\n{marker}\n\n{body}\n"


def _render_skill_md(app: str, skill_md: str) -> str:
    marker = _managed_marker(app)
    body = skill_md.strip()
    if m := _FRONTMATTER_RE.match(body):
        fm = m.group(0).rstrip("\r\n")
        rest = body[m.end() :].lstrip("\r\n")
        return f"{fm}\n\n{marker}\n\n{rest}\n" if rest else f"{fm}\n\n{marker}\n"
    return f"{marker}\n\n{body}\n"


def _prune_legacy_bundle_files(target: Path) -> list[str]:
    pruned: list[str] = []
    for rel_dir in LEGACY_PRUNE_DIRS:
        p = target / rel_dir
        if _is_path_link(p):
            raise PermissionError(f"symlink disallowed: {p}")
        if p.is_dir():
            for root, dirs, files in os.walk(p, followlinks=False):
                rp = Path(root)
                for d in dirs:
                    if _is_path_link(rp / d):
                        raise PermissionError(f"symlink disallowed: {rp / d}")
                for f in files:
                    if _is_path_link(rp / f):
                        raise PermissionError(f"symlink disallowed: {rp / f}")
            shutil.rmtree(p)
            pruned.append(f"{rel_dir}/")
        elif p.exists():
            p.unlink()
            pruned.append(rel_dir)
    for rel_file in LEGACY_PRUNE_FILES:
        fp = target / rel_file
        if _is_path_link(fp):
            raise PermissionError(f"symlink disallowed: {fp}")
        if fp.is_file():
            fp.unlink()
            pruned.append(rel_file)
            parent = fp.parent
            while parent != target and parent.is_dir():
                try:
                    parent.rmdir()
                except OSError:
                    break
                parent = parent.parent
    return pruned


class AntigravityApp(StdioApp):
    name = "antigravity"
    version = "0.1.0"
    provides = ("harness", "guard")

    def __init__(self) -> None:
        super().__init__()
        self.register("harness.install", self.harness_install)
        self.register("harness.check", self.harness_check)
        self.register("harness.uninstall", self.harness_uninstall)
        self.register("harness.sync_rules", self.harness_sync_rules)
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
        pruned = _prune_legacy_bundle_files(target)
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
            "pruned": pruned,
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

    def harness_sync_rules(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_root = str(params.get("project_root") or "").strip()
        if not raw_root:
            raise ValueError("project_root is required")
        project_root = Path(raw_root).expanduser()
        _assert_no_links(project_root)
        if not project_root.is_dir():
            raise FileNotFoundError(f"project_root not found: {project_root}")

        entries = _normalize_sync_entries(params)
        agents_dir = project_root / ".agents"
        rules_dir = agents_dir / "rules"
        skills_dir = agents_dir / "skills"
        for d in (agents_dir, rules_dir, skills_dir):
            if _is_path_link(d):
                raise PermissionError(f"symlink disallowed: {d}")

        written: list[str] = []
        removed: list[str] = []
        skipped: list[str] = []
        active_rule_files: set[str] = set()
        active_skill_dirs: set[str] = set()

        for ent in entries:
            app = ent["app"]
            agents_md = ent["agents_md"].strip()
            skill_md = ent["skill_md"].strip()

            if agents_md:
                rule_name = f"dg-{app}.md"
                active_rule_files.add(rule_name)
                rules_dir.mkdir(parents=True, exist_ok=True)
                _assert_no_links(rules_dir, stop_at=project_root)
                rule_dst = rules_dir / rule_name
                if _is_path_link(rule_dst):
                    raise PermissionError(f"symlink disallowed: {rule_dst}")
                if rule_dst.exists():
                    existing = rule_dst.read_text(encoding="utf-8")
                    if MANAGED_MARKER_PREFIX not in existing:
                        raise PermissionError(f"refusing to overwrite unmanaged rule file: {rule_dst}")
                rule_dst.write_text(_render_rule_md(app, agents_md), encoding="utf-8")
                written.append(f".agents/rules/{rule_name}")

            if skill_md:
                skill_dir_name = f"dg-{app}"
                active_skill_dirs.add(skill_dir_name)
                skills_dir.mkdir(parents=True, exist_ok=True)
                _assert_no_links(skills_dir, stop_at=project_root)
                skill_subdir = skills_dir / skill_dir_name
                if _is_path_link(skill_subdir):
                    raise PermissionError(f"symlink disallowed: {skill_subdir}")
                skill_subdir.mkdir(parents=True, exist_ok=True)
                skill_dst = skill_subdir / "SKILL.md"
                if _is_path_link(skill_dst):
                    raise PermissionError(f"symlink disallowed: {skill_dst}")
                if skill_dst.exists():
                    existing = skill_dst.read_text(encoding="utf-8")
                    if MANAGED_MARKER_PREFIX not in existing:
                        raise PermissionError(f"refusing to overwrite unmanaged skill file: {skill_dst}")
                skill_dst.write_text(_render_skill_md(app, skill_md), encoding="utf-8")
                written.append(f".agents/skills/{skill_dir_name}/SKILL.md")

        if rules_dir.is_dir():
            for cand in sorted(rules_dir.glob("dg-*.md")):
                if cand.name in active_rule_files:
                    continue
                if _is_path_link(cand):
                    raise PermissionError(f"symlink disallowed: {cand}")
                if not cand.is_file():
                    continue
                if MANAGED_MARKER_PREFIX in cand.read_text(encoding="utf-8", errors="replace"):
                    cand.unlink()
                    removed.append(f".agents/rules/{cand.name}")
                else:
                    skipped.append(f".agents/rules/{cand.name}")

        if skills_dir.is_dir():
            for cand_dir in sorted(skills_dir.glob("dg-*")):
                if cand_dir.name in active_skill_dirs:
                    continue
                if _is_path_link(cand_dir):
                    raise PermissionError(f"symlink disallowed: {cand_dir}")
                if not cand_dir.is_dir():
                    continue
                skill_file = cand_dir / "SKILL.md"
                if _is_path_link(skill_file):
                    raise PermissionError(f"symlink disallowed: {skill_file}")
                if skill_file.is_file():
                    if MANAGED_MARKER_PREFIX in skill_file.read_text(encoding="utf-8", errors="replace"):
                        skill_file.unlink()
                        removed.append(f".agents/skills/{cand_dir.name}/SKILL.md")
                        try:
                            cand_dir.rmdir()
                        except OSError:
                            pass
                    else:
                        skipped.append(f".agents/skills/{cand_dir.name}/SKILL.md")

        return {
            "ok": True,
            "project_root": str(project_root),
            "written": written,
            "pruned": removed,
            "removed": removed,
            "skipped": skipped,
        }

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
        raw_pr = str(ctx_map.get("project_root") or "").strip()
        pr_path = Path(raw_pr) if raw_pr else None
        has_cfg = bool(
            pr_path
            and (
                _is_path_link(pr_path / ".delivery-gate")
                or (pr_path / ".delivery-gate" / "config.json").exists()
                or _is_path_link(pr_path / ".delivery-gate" / "config.json")
            )
        )
        res = _guard._eval_layer_a(
            tool_name,
            _guard.normalize_mcp_tool_name(tool_name),
            ea,
            None,
            cwd=str(ctx_map.get("cwd") or "") or None,
            root_sid=str(ctx_map.get("root_session_id") or ctx_map.get("session_id") or ""),
            home_dir=home_dir,
            state_dir=state_dir,
            has_cfg=has_cfg,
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
