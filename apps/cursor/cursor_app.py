"""Cursor IDE harness installer and per-project .mdc rule projector (api_version: 1)."""

from __future__ import annotations

import json
import os
import re
import sys
from pathlib import Path
from typing import Any, Mapping, Sequence

_APP_DIR = Path(__file__).resolve().parent
_ROOT = _APP_DIR.parents[1]
if str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

MANAGED_MARKER_PREFIX = "<!-- delivery-gate:managed"
_APP_IDENT_RE = re.compile(r"^[A-Za-z0-9._-]+$")
_FRONTMATTER_RE = re.compile(r"^---\r?\n.*?\r?\n---\r?\n?", re.DOTALL)
_PRE_MARKER = "guard check --stdin-json"
_STOP_MARKER = "guard stop --stdin-json"
_MCP_KEYS = ("delivery-gate-ro", "delivery-gate-rw")


def _is_win(os_name: str) -> bool:
    low = os_name.strip().lower()
    if low in ("windows", "nt", "win32", "windows-amd64"):
        return True
    if low in ("linux", "darwin", "macos", "posix", "linux-amd64", "darwin-arm64"):
        return False
    return os.name == "nt"


def _is_link(path: Path) -> bool:
    return path.is_symlink() or bool(getattr(path, "is_junction", lambda: False)())


def _no_links(path: Path, *, stop_at: Path | None = None) -> None:
    cur = path
    stop = stop_at.resolve(strict=False) if stop_at is not None else None
    while True:
        if _is_link(cur):
            raise PermissionError(f"symlink disallowed: {cur}")
        if stop is not None and cur.resolve(strict=False) == stop:
            break
        if cur == cur.parent:
            break
        cur = cur.parent


def _dg_bin(params: Mapping[str, Any], env: Mapping[str, str], is_win: bool) -> str:
    if exp := str(params.get("delivery_gate_bin") or "").strip():
        return exp
    raw = env.get("home_dir") or os.environ.get("DELIVERY_GATE_HOME", "").strip()
    hd = Path(raw).expanduser() if raw else (Path.home() / ".delivery-gate")
    return str(hd / "bin" / ("delivery-gate.exe" if is_win else "delivery-gate"))


def _quote(bin_path: str) -> str:
    return f'"{bin_path}"' if " " in bin_path else bin_path


def _read_json(path: Path) -> dict[str, Any]:
    if not path.exists():
        return {}
    raw = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(raw, Mapping):
        raise ValueError(f"expected JSON object in {path}")
    return dict(raw)


def _merge_mcp(existing: Mapping[str, Any], dg_bin: str) -> dict[str, Any]:
    out = dict(existing)
    srvs = dict(out.get("mcpServers") or {}) if isinstance(out.get("mcpServers"), Mapping) else {}
    srvs["delivery-gate-ro"] = {"command": dg_bin, "args": ["mcp", "--mode", "ro"]}
    srvs["delivery-gate-rw"] = {"command": dg_bin, "args": ["mcp", "--mode", "rw"]}
    out["mcpServers"] = srvs
    return out


def _unmerge_mcp(existing: Mapping[str, Any]) -> dict[str, Any]:
    out = dict(existing)
    if isinstance(out.get("mcpServers"), Mapping):
        srvs = {k: v for k, v in out["mcpServers"].items() if k not in _MCP_KEYS}
        if srvs:
            out["mcpServers"] = srvs
        else:
            out.pop("mcpServers", None)
    return out


def _merge_hooks(existing: Mapping[str, Any], dg_bin: str) -> dict[str, Any]:
    out = dict(existing)
    out.setdefault("version", 1)
    hooks = dict(out.get("hooks") or {}) if isinstance(out.get("hooks"), Mapping) else {}
    qbin = _quote(dg_bin)
    pre = [e for e in (hooks.get("preToolUse") or []) if not (isinstance(e, Mapping) and _PRE_MARKER in str(e.get("command") or ""))]
    pre.append({"command": f"{qbin} {_PRE_MARKER} --json", "timeout": 15})
    stop = [e for e in (hooks.get("stop") or []) if not (isinstance(e, Mapping) and _STOP_MARKER in str(e.get("command") or ""))]
    stop.append({"command": f"{qbin} {_STOP_MARKER} --json", "timeout": 15})
    hooks["preToolUse"] = pre
    hooks["stop"] = stop
    out["hooks"] = hooks
    return out


def _unmerge_hooks(existing: Mapping[str, Any]) -> dict[str, Any]:
    out = dict(existing)
    hooks = dict(out.get("hooks") or {}) if isinstance(out.get("hooks"), Mapping) else {}
    for key, marker in (("preToolUse", _PRE_MARKER), ("stop", _STOP_MARKER)):
        if isinstance(hooks.get(key), list):
            kept = [e for e in hooks[key] if not (isinstance(e, Mapping) and marker in str(e.get("command") or ""))]
            if kept:
                hooks[key] = kept
            else:
                hooks.pop(key, None)
    if hooks:
        out["hooks"] = hooks
    else:
        out.pop("hooks", None)
    return out


def _norm_entries(params: Mapping[str, Any]) -> list[dict[str, str]]:
    raw = params.get("apps") if "apps" in params else params.get("rules")
    if raw is None:
        return []
    if not isinstance(raw, (Mapping, Sequence)) or isinstance(raw, (str, bytes)):
        raise ValueError("apps must be a list or mapping")
    out: list[dict[str, str]] = []
    items = sorted(raw.items()) if isinstance(raw, Mapping) else raw
    for entry in items:
        if isinstance(raw, Mapping):
            app_raw, item = entry
            m = item if isinstance(item, Mapping) else {"agents_md": str(item or "")}
        else:
            if not isinstance(entry, Mapping):
                raise ValueError("each app rule entry must be an object")
            app_raw, m = entry.get("app") or entry.get("name"), entry
        app = str(app_raw or "").strip()
        if not app or app in (".", "..") or not _APP_IDENT_RE.fullmatch(app):
            raise ValueError(f"invalid app identifier: {app_raw!r}")
        out.append({
            "app": app,
            "agents_md": str(m.get("agents_md") or m.get("AGENTS.md") or m.get("content") or ""),
            "skill_md": str(m.get("skill_md") or m.get("SKILL.md") or ""),
        })
    return out


def _render_skill_md(app: str, text: str) -> str:
    marker = f"<!-- delivery-gate:managed app={app} -->"
    body = text.strip()
    if m := _FRONTMATTER_RE.match(body):
        fm = m.group(0).rstrip("\r\n")
        rest = body[m.end() :].lstrip("\r\n")
        return f"{fm}\n\n{marker}\n\n{rest}\n" if rest else f"{fm}\n\n{marker}\n"
    return f"{marker}\n\n{body}\n"


def _render_mdc(app: str, agents_md: str) -> str:
    marker = f"<!-- delivery-gate:managed app={app} -->"
    body = agents_md.strip()
    if m := _FRONTMATTER_RE.match(body):
        fm = m.group(0).rstrip("\r\n")
        rest = body[m.end() :].lstrip("\r\n")
        if "alwaysApply:" not in fm:
            fm_lines = fm.splitlines()
            fm = "\n".join([fm_lines[0], "alwaysApply: true", *fm_lines[1:]])
        return f"{fm}\n\n{marker}\n\n{rest}\n" if rest else f"{fm}\n\n{marker}\n"
    return f"---\nalwaysApply: true\n---\n\n{marker}\n\n{body}\n"


class CursorApp(StdioApp):
    name = "cursor"
    version = "0.3.0"
    provides = ("harness",)

    def __init__(self) -> None:
        super().__init__()
        self.register("harness.install", self.harness_install)
        self.register("harness.check", self.harness_check)
        self.register("harness.uninstall", self.harness_uninstall)
        self.register("harness.sync_rules", self.harness_sync_rules)

    def _target(self, params: Mapping[str, Any]) -> Path:
        raw = params.get("target_dir")
        p = Path(str(raw)).expanduser() if raw else (Path.home() / ".cursor")
        if _is_link(p):
            raise PermissionError(f"symlink disallowed: {p}")
        return p

    def harness_install(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        os_name = str(params.get("os_name") or ("windows" if os.name == "nt" else "linux"))
        dg_bin = _dg_bin(params, self.env, _is_win(os_name))
        target.mkdir(parents=True, exist_ok=True)
        mcp_p, hooks_p = target / "mcp.json", target / "hooks.json"
        for p in (mcp_p, hooks_p):
            if _is_link(p):
                raise PermissionError(f"symlink disallowed: {p}")
        mcp_p.write_text(json.dumps(_merge_mcp(_read_json(mcp_p), dg_bin), indent=2) + "\n", encoding="utf-8")
        hooks_p.write_text(json.dumps(_merge_hooks(_read_json(hooks_p), dg_bin), indent=2) + "\n", encoding="utf-8")
        return {"ok": True, "target_dir": str(target), "delivery_gate_bin": dg_bin, "files": ["mcp.json", "hooks.json"]}

    def harness_check(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        os_name = str(params.get("os_name") or ("windows" if os.name == "nt" else "linux"))
        dg_bin = _dg_bin(params, self.env, _is_win(os_name))
        if not target.is_dir():
            return {"ok": False, "installed": False, "target_dir": str(target), "missing": ["mcp.json", "hooks.json"], "drifted": []}
        missing: list[str] = []
        drifted: list[str] = []
        mcp_p, hooks_p = target / "mcp.json", target / "hooks.json"
        if not mcp_p.is_file():
            missing.append("mcp.json")
        else:
            srvs = _read_json(mcp_p).get("mcpServers") or {}
            exp_ro = {"command": dg_bin, "args": ["mcp", "--mode", "ro"]}
            exp_rw = {"command": dg_bin, "args": ["mcp", "--mode", "rw"]}
            if not isinstance(srvs, Mapping) or srvs.get("delivery-gate-ro") != exp_ro or srvs.get("delivery-gate-rw") != exp_rw:
                drifted.append("mcp.json")
        if not hooks_p.is_file():
            missing.append("hooks.json")
        else:
            qbin = _quote(dg_bin)
            hooks = _read_json(hooks_p).get("hooks") or {}
            pre_ok = isinstance(hooks, Mapping) and any(isinstance(e, Mapping) and e.get("command") == f"{qbin} {_PRE_MARKER} --json" for e in (hooks.get("preToolUse") or ()))
            stop_ok = isinstance(hooks, Mapping) and any(isinstance(e, Mapping) and e.get("command") == f"{qbin} {_STOP_MARKER} --json" for e in (hooks.get("stop") or ()))
            if not (pre_ok and stop_ok):
                drifted.append("hooks.json")
        return {"ok": not missing and not drifted, "installed": True, "target_dir": str(target), "missing": missing, "drifted": drifted}

    def harness_uninstall(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        removed: list[str] = []
        if not target.exists():
            return {"ok": True, "target_dir": str(target), "removed": removed}
        mcp_p, hooks_p = target / "mcp.json", target / "hooks.json"
        if mcp_p.is_file() and not _is_link(mcp_p):
            mcp_p.write_text(json.dumps(_unmerge_mcp(_read_json(mcp_p)), indent=2) + "\n", encoding="utf-8")
            removed.append("mcp.json (delivery-gate)")
        if hooks_p.is_file() and not _is_link(hooks_p):
            hooks_p.write_text(json.dumps(_unmerge_hooks(_read_json(hooks_p)), indent=2) + "\n", encoding="utf-8")
            removed.append("hooks.json (delivery-gate)")
        return {"ok": True, "target_dir": str(target), "removed": removed}

    def harness_sync_rules(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_root = str(params.get("project_root") or "").strip()
        if not raw_root:
            raise ValueError("project_root is required")
        project_root = Path(raw_root).expanduser()
        _no_links(project_root)
        if not project_root.is_dir():
            raise FileNotFoundError(f"project_root not found: {project_root}")

        entries = _norm_entries(params)
        base_dir = project_root / ".cursor"
        rules_dir = base_dir / "rules"
        skills_dir = base_dir / "skills"
        for d in (base_dir, rules_dir, skills_dir):
            if _is_link(d):
                raise PermissionError(f"symlink disallowed: {d}")

        written: list[str] = []
        removed: list[str] = []
        skipped: list[str] = []
        active_rules: set[str] = set()
        active_skills: set[str] = set()

        for ent in entries:
            app, agents_md, skill_md = ent["app"], ent["agents_md"].strip(), ent["skill_md"].strip()
            if agents_md:
                rname = f"dg-{app}.mdc"
                active_rules.add(rname)
                rules_dir.mkdir(parents=True, exist_ok=True)
                _no_links(rules_dir, stop_at=project_root)
                rdst = rules_dir / rname
                if _is_link(rdst):
                    raise PermissionError(f"symlink disallowed: {rdst}")
                if rdst.exists() and MANAGED_MARKER_PREFIX not in rdst.read_text(encoding="utf-8"):
                    raise PermissionError(f"refusing to overwrite unmanaged rule file: {rdst}")
                rdst.write_text(_render_mdc(app, agents_md), encoding="utf-8")
                written.append(f".cursor/rules/{rname}")
            if skill_md:
                sdir_name = f"dg-{app}"
                active_skills.add(sdir_name)
                skills_dir.mkdir(parents=True, exist_ok=True)
                _no_links(skills_dir, stop_at=project_root)
                ssub = skills_dir / sdir_name
                if _is_link(ssub):
                    raise PermissionError(f"symlink disallowed: {ssub}")
                ssub.mkdir(parents=True, exist_ok=True)
                sdst = ssub / "SKILL.md"
                if _is_link(sdst):
                    raise PermissionError(f"symlink disallowed: {sdst}")
                if sdst.exists() and MANAGED_MARKER_PREFIX not in sdst.read_text(encoding="utf-8"):
                    raise PermissionError(f"refusing to overwrite unmanaged skill file: {sdst}")
                sdst.write_text(_render_skill_md(app, skill_md), encoding="utf-8")
                written.append(f".cursor/skills/{sdir_name}/SKILL.md")

        if rules_dir.is_dir():
            for cand in sorted(rules_dir.glob("dg-*.mdc")):
                if cand.name in active_rules:
                    continue
                if _is_link(cand):
                    raise PermissionError(f"symlink disallowed: {cand}")
                if cand.is_file() and MANAGED_MARKER_PREFIX in cand.read_text(encoding="utf-8", errors="replace"):
                    cand.unlink()
                    removed.append(f".cursor/rules/{cand.name}")
                elif cand.is_file():
                    skipped.append(f".cursor/rules/{cand.name}")

        if skills_dir.is_dir():
            for cand_dir in sorted(skills_dir.glob("dg-*")):
                if cand_dir.name in active_skills:
                    continue
                if _is_link(cand_dir):
                    raise PermissionError(f"symlink disallowed: {cand_dir}")
                sf = cand_dir / "SKILL.md"
                if _is_link(sf):
                    raise PermissionError(f"symlink disallowed: {sf}")
                if cand_dir.is_dir() and sf.is_file():
                    if MANAGED_MARKER_PREFIX in sf.read_text(encoding="utf-8", errors="replace"):
                        sf.unlink()
                        removed.append(f".cursor/skills/{cand_dir.name}/SKILL.md")
                        try:
                            cand_dir.rmdir()
                        except OSError:
                            pass
                    else:
                        skipped.append(f".cursor/skills/{cand_dir.name}/SKILL.md")

        return {"ok": True, "project_root": str(project_root), "written": written, "pruned": removed, "removed": removed, "skipped": skipped}


def main(argv: list[str] | None = None) -> int:
    return run_cli(CursorApp, "delivery-gate cursor harness app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
