"""Claude Code IDE harness installer and per-project rule projector (api_version: 1)."""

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
_HOOK_CMD_MARKER = "guard check --stdin-json"
_STOP_CMD_MARKER = "guard stop --stdin-json"
_PLUGIN_REL = (
    "plugins/delivery-gate/.claude-plugin/plugin.json",
    "plugins/delivery-gate/.mcp.json",
    "plugins/delivery-gate/hooks/hooks.json",
)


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


def _plugin_files(dg_bin: str) -> dict[str, str]:
    qbin = _quote(dg_bin)
    plugin_json = {
        "name": "delivery-gate",
        "version": "0.2.2",
        "description": "Pull request merge gate and workspace isolation harness for Claude Code.",
    }
    mcp_json = {
        "mcpServers": {
            "delivery-gate-ro": {"command": dg_bin, "args": ["mcp", "--mode", "ro"]},
            "delivery-gate-rw": {"command": dg_bin, "args": ["mcp", "--mode", "rw"]},
        }
    }
    hooks_json = {
        "hooks": {
            "PreToolUse": [
                {
                    "matcher": "*",
                    "hooks": [{"type": "command", "command": f"{qbin} {_HOOK_CMD_MARKER} --json", "timeout": 15}],
                }
            ],
            "Stop": [
                {
                    "hooks": [{"type": "command", "command": f"{qbin} {_STOP_CMD_MARKER} --json", "timeout": 15}],
                }
            ],
        }
    }
    return {
        _PLUGIN_REL[0]: json.dumps(plugin_json, indent=2) + "\n",
        _PLUGIN_REL[1]: json.dumps(mcp_json, indent=2) + "\n",
        _PLUGIN_REL[2]: json.dumps(hooks_json, indent=2) + "\n",
    }


def _is_dg_hook(entry: Any, marker: str) -> bool:
    if not isinstance(entry, Mapping):
        return False
    for h in entry.get("hooks") or ():
        if isinstance(h, Mapping) and marker in str(h.get("command") or ""):
            return True
    return marker in str(entry.get("command") or "")


def _merge_settings(existing: Mapping[str, Any], dg_bin: str) -> dict[str, Any]:
    out = dict(existing)
    hooks = dict(out.get("hooks") or {}) if isinstance(out.get("hooks"), Mapping) else {}
    qbin = _quote(dg_bin)
    pre = [e for e in (hooks.get("PreToolUse") or []) if not _is_dg_hook(e, _HOOK_CMD_MARKER)]
    pre.append({"matcher": "*", "hooks": [{"type": "command", "command": f"{qbin} {_HOOK_CMD_MARKER} --json", "timeout": 15}]})
    stop = [e for e in (hooks.get("Stop") or []) if not _is_dg_hook(e, _STOP_CMD_MARKER)]
    stop.append({"hooks": [{"type": "command", "command": f"{qbin} {_STOP_CMD_MARKER} --json", "timeout": 15}]})
    hooks["PreToolUse"] = pre
    hooks["Stop"] = stop
    out["hooks"] = hooks
    return out


def _unmerge_settings(existing: Mapping[str, Any]) -> dict[str, Any]:
    out = dict(existing)
    hooks = dict(out.get("hooks") or {}) if isinstance(out.get("hooks"), Mapping) else {}
    if "PreToolUse" in hooks and isinstance(hooks["PreToolUse"], list):
        pre = [e for e in hooks["PreToolUse"] if not _is_dg_hook(e, _HOOK_CMD_MARKER)]
        if pre:
            hooks["PreToolUse"] = pre
        else:
            hooks.pop("PreToolUse", None)
    if "Stop" in hooks and isinstance(hooks["Stop"], list):
        stop = [e for e in hooks["Stop"] if not _is_dg_hook(e, _STOP_CMD_MARKER)]
        if stop:
            hooks["Stop"] = stop
        else:
            hooks.pop("Stop", None)
    if hooks:
        out["hooks"] = hooks
    else:
        out.pop("hooks", None)
    return out


def _read_json(path: Path) -> dict[str, Any]:
    if not path.exists():
        return {}
    raw = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(raw, Mapping):
        raise ValueError(f"expected JSON object in {path}")
    return dict(raw)


def _norm_entries(params: Mapping[str, Any]) -> list[dict[str, str]]:
    raw = params.get("apps") if "apps" in params else params.get("rules")
    if raw is None:
        return []
    out: list[dict[str, str]] = []
    items = sorted(raw.items()) if isinstance(raw, Mapping) else raw
    if not isinstance(raw, (Mapping, Sequence)) or isinstance(raw, (str, bytes)):
        raise ValueError("apps must be a list or mapping")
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


def _render_md(app: str, text: str) -> str:
    marker = f"<!-- delivery-gate:managed app={app} -->"
    body = text.strip()
    if m := _FRONTMATTER_RE.match(body):
        fm = m.group(0).rstrip("\r\n")
        rest = body[m.end() :].lstrip("\r\n")
        return f"{fm}\n\n{marker}\n\n{rest}\n" if rest else f"{fm}\n\n{marker}\n"
    return f"{marker}\n\n{body}\n"


class ClaudeCodeApp(StdioApp):
    name = "claude-code"
    version = "0.2.2"
    provides = ("harness",)

    def __init__(self) -> None:
        super().__init__()
        self.register("harness.install", self.harness_install)
        self.register("harness.check", self.harness_check)
        self.register("harness.uninstall", self.harness_uninstall)
        self.register("harness.sync_rules", self.harness_sync_rules)

    def _target(self, params: Mapping[str, Any]) -> Path:
        raw = params.get("target_dir")
        p = Path(str(raw)).expanduser() if raw else (Path.home() / ".claude")
        if _is_link(p):
            raise PermissionError(f"symlink disallowed: {p}")
        return p

    def harness_install(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        os_name = str(params.get("os_name") or ("windows" if os.name == "nt" else "linux"))
        dg_bin = _dg_bin(params, self.env, _is_win(os_name))
        target.mkdir(parents=True, exist_ok=True)
        files = _plugin_files(dg_bin)
        written: list[str] = []
        for rel, content in files.items():
            dst = target / rel
            _no_links(dst, stop_at=target)
            dst.parent.mkdir(parents=True, exist_ok=True)
            dst.write_text(content, encoding="utf-8")
            written.append(rel)
        st_path = target / "settings.json"
        if _is_link(st_path):
            raise PermissionError(f"symlink disallowed: {st_path}")
        merged = _merge_settings(_read_json(st_path), dg_bin)
        st_path.write_text(json.dumps(merged, indent=2) + "\n", encoding="utf-8")
        written.append("settings.json")
        return {"ok": True, "target_dir": str(target), "delivery_gate_bin": dg_bin, "files": written}

    def harness_check(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        os_name = str(params.get("os_name") or ("windows" if os.name == "nt" else "linux"))
        dg_bin = _dg_bin(params, self.env, _is_win(os_name))
        if not target.is_dir():
            return {"ok": False, "installed": False, "target_dir": str(target), "missing": [*_PLUGIN_REL, "settings.json"], "drifted": []}
        missing: list[str] = []
        drifted: list[str] = []
        for rel, expected in _plugin_files(dg_bin).items():
            dst = target / rel
            if not dst.is_file():
                missing.append(rel)
            elif dst.read_text(encoding="utf-8") != expected:
                drifted.append(rel)
        st_path = target / "settings.json"
        if not st_path.is_file():
            missing.append("settings.json")
        else:
            qbin = _quote(dg_bin)
            st_data = _read_json(st_path)
            hooks = st_data.get("hooks") if isinstance(st_data.get("hooks"), Mapping) else {}
            pre_ok = any(_is_dg_hook(e, f"{qbin} {_HOOK_CMD_MARKER}") for e in (hooks.get("PreToolUse") or ()))
            stop_ok = any(_is_dg_hook(e, f"{qbin} {_STOP_CMD_MARKER}") for e in (hooks.get("Stop") or ()))
            if not (pre_ok and stop_ok):
                drifted.append("settings.json")
        return {"ok": not missing and not drifted, "installed": True, "target_dir": str(target), "missing": missing, "drifted": drifted}

    def harness_uninstall(self, params: dict[str, Any]) -> dict[str, Any]:
        target = self._target(params)
        removed: list[str] = []
        if not target.exists():
            return {"ok": True, "target_dir": str(target), "removed": removed}
        for rel in _PLUGIN_REL:
            dst = target / rel
            if dst.is_file() and not _is_link(dst):
                dst.unlink()
                removed.append(rel)
        pdir = target / "plugins" / "delivery-gate"
        if pdir.is_dir() and not _is_link(pdir):
            for d in sorted((p for p in pdir.rglob("*") if p.is_dir() and not _is_link(p)), key=lambda p: len(p.parts), reverse=True):
                try:
                    d.rmdir()
                except OSError:
                    pass
            try:
                pdir.rmdir()
            except OSError:
                pass
        st_path = target / "settings.json"
        if st_path.is_file() and not _is_link(st_path):
            cleaned = _unmerge_settings(_read_json(st_path))
            st_path.write_text(json.dumps(cleaned, indent=2) + "\n", encoding="utf-8")
            removed.append("settings.json (hooks)")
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
        base_dir = project_root / ".claude"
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
                rname = f"dg-{app}.md"
                active_rules.add(rname)
                rules_dir.mkdir(parents=True, exist_ok=True)
                _no_links(rules_dir, stop_at=project_root)
                rdst = rules_dir / rname
                if _is_link(rdst):
                    raise PermissionError(f"symlink disallowed: {rdst}")
                if rdst.exists() and MANAGED_MARKER_PREFIX not in rdst.read_text(encoding="utf-8"):
                    raise PermissionError(f"refusing to overwrite unmanaged rule file: {rdst}")
                rdst.write_text(_render_md(app, agents_md), encoding="utf-8")
                written.append(f".claude/rules/{rname}")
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
                sdst.write_text(_render_md(app, skill_md), encoding="utf-8")
                written.append(f".claude/skills/{sdir_name}/SKILL.md")

        if rules_dir.is_dir():
            for cand in sorted(rules_dir.glob("dg-*.md")):
                if cand.name in active_rules:
                    continue
                if _is_link(cand):
                    raise PermissionError(f"symlink disallowed: {cand}")
                if cand.is_file() and MANAGED_MARKER_PREFIX in cand.read_text(encoding="utf-8", errors="replace"):
                    cand.unlink()
                    removed.append(f".claude/rules/{cand.name}")
                elif cand.is_file():
                    skipped.append(f".claude/rules/{cand.name}")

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
                        removed.append(f".claude/skills/{cand_dir.name}/SKILL.md")
                        try:
                            cand_dir.rmdir()
                        except OSError:
                            pass
                    else:
                        skipped.append(f".claude/skills/{cand_dir.name}/SKILL.md")

        return {"ok": True, "project_root": str(project_root), "written": written, "pruned": removed, "removed": removed, "skipped": skipped}


def main(argv: list[str] | None = None) -> int:
    return run_cli(ClaudeCodeApp, "delivery-gate claude-code harness app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
