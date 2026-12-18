#!/usr/bin/env python3
"""Standalone Antigravity PreToolUse and Stop guard binary (Layer A + Layer B bridge)."""

from __future__ import annotations

import contextlib
import hashlib
import json
import os
import posixpath
import re
import secrets
import shutil
import subprocess
import sys
import urllib.request
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence

sys.dont_write_bytecode = True

_EXT = (".exe", ".cmd", ".bat", ".ps1", ".sh", ".py")
_SH = frozenset(("bash", "sh", "dash", "zsh"))
_PW = frozenset(("pwsh", "powershell"))
_PY_RE = re.compile(r"^python(?:3(?:\.\d+)?)?$")
_OPS = frozenset(("&&", "||", ";", "|", "&", "\n"))
_REDIR_OPS = frozenset((">", ">>", ">|", "&>", "1>", "2>", "1>>", "2>>"))
_REDIR_RE = re.compile(r"^(?:[12]?>>?|&>)\S")
_FD_DUP_RE = re.compile(r"^[12]?>&\d+$")

_GC_RE = re.compile(
    r"(?:^|[/\\'\"(\s=])\.gemini/config/plugins/delivery-gate(?:[/\\'\"\s)]|$)"
)
_DG_SUB_RE = re.compile(
    r"(?:^|[/\\'\"(\s=:])\.delivery-gate(?:[/\\]([^'\"\s),;]+)|(?=[/\\'\"\s),;]|$))"
)
_SN_RE = re.compile(
    r"^\s*(?:(?:(?!\[Message\])[\s\S]){0,512}<SYSTEM_MESSAGE>\s*)?"
    r"\[Message\]\s+(?:[a-zA-Z_]+=\S+\s+)*sender=([A-Za-z0-9][A-Za-z0-9_-]{0,127})\b"
)
_SID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$")
_ENV_ASSIGN_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*=")
_REPO_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$")

_HMUT = frozenset(
    "write_file edit_file write_to_file replace_file_content "
    "multi_replace_file_content delete_file move_file create_file".split()
)
_MT = _HMUT | frozenset(("notebook_edit",))
_RO = frozenset(
    "read_file view_file grep_search find_by_name list_dir "
    "pr_gate_status gate_config_get".split()
)
_MCP_SFX = tuple(
    sorted(
        (
            "gate_override_set gate_config_set gate_config_get pr_gate_status "
            "gate_merge"
        ).split(),
        key=len,
        reverse=True,
    )
)
_PK = (
    "TargetFile target_file Path path file_path AbsolutePath DirectoryPath "
    "SearchPath SearchDirectory target_path destination dest source src"
).split()
_MC = frozenset(
    (
        "rm mv cp tee chmod chown ln touch mkdir rmdir truncate dd install patch mktemp "
        "set-content add-content out-file remove-item move-item copy-item new-item "
        "rename-item clear-content del erase rd copy move ren rename"
    ).split()
)
_MG = frozenset(
    "add commit apply checkout switch restore reset clean rebase merge cherry-pick revert rm mv push".split()
)
_REP = frozenset(("sudo", "winget", "choco"))
_EOK = frozenset((".env.example", ".env.sample", ".env.template"))
_RANK = {"allow": 0, "rewrite": 1, "ask": 2, "force_ask": 2, "deny": 3}


def _n(s: Any) -> str:
    return str(s).replace("\\", "/").lower()


def _s(v: Any) -> str:
    return str(v or "").strip()


def _is_path_link(p: Path) -> bool:
    return p.is_symlink() or bool(getattr(p, "is_junction", lambda: False)())


def _sx(tok: str) -> str:
    lo = tok.lower()
    for ext in _EXT:
        if lo.endswith(ext):
            return tok[: -len(ext)]
    return tok


def _cmd(tok: str) -> str:
    return _sx(tok.replace("\\", "/").rsplit("/", 1)[-1].lower())


def _ap(raw: str, base: Path | None = None) -> str:
    norm_raw = raw.replace("\\", "/") if raw.startswith(("~/", "~\\")) else raw
    try:
        p = Path(norm_raw).expanduser()
    except RuntimeError:
        p = Path(norm_raw)
    joined = (base / p) if (not p.is_absolute() and base is not None) else p
    return os.path.normpath(str(joined)).replace("\\", "/").rstrip("/")


def _in_dir(path: str, root: str) -> bool:
    return bool(root) and (path == root or path.startswith(root + "/"))


def _resolve_dg_env() -> tuple[Path, Path]:
    raw_home = os.environ.get("DELIVERY_GATE_HOME", "").strip()
    home_dir = Path(raw_home).expanduser() if raw_home else (Path.home() / ".delivery-gate")
    raw_state = os.environ.get("PR_GATE_STATE_DIR", "").strip()
    state_dir = Path(raw_state).expanduser() if raw_state else (home_dir / "state")
    return home_dir, state_dir


def resolve_delivery_gate_bin() -> str | None:
    if explicit := os.environ.get("DELIVERY_GATE_BIN", "").strip():
        return explicit
    home_dir, _ = _resolve_dg_env()
    exe = "delivery-gate.exe" if os.name == "nt" else "delivery-gate"
    cand = home_dir / "bin" / exe
    if cand.is_file():
        return str(cand)
    for name in ("delivery-gate", "pr-gate"):
        if found := shutil.which(name):
            return found
    return None


def _read_session_root(state_dir: Path, sid: str) -> str | None:
    root_dir = state_dir / "session-roots"
    p = root_dir / f"{hashlib.sha256(sid.encode('utf-8')).hexdigest()}.json"
    if _is_path_link(state_dir) or _is_path_link(root_dir) or _is_path_link(p):
        raise PermissionError(f"symlink: {p}")
    if not p.is_file():
        return None
    raw = json.loads(p.read_text(encoding="utf-8"))
    return str(raw.get("root_session_id") or "").strip() or None if isinstance(raw, dict) else None


def _save_session_root(state_dir: Path, sid: str, root_id: str) -> None:
    root_dir = state_dir / "session-roots"
    p = root_dir / f"{hashlib.sha256(sid.encode('utf-8')).hexdigest()}.json"
    if _is_path_link(state_dir) or _is_path_link(root_dir) or _is_path_link(p):
        raise PermissionError(f"symlink: {p}")
    root_dir.mkdir(parents=True, exist_ok=True)
    try:
        os.chmod(root_dir, 0o700)
    except OSError:
        pass
    tmp = root_dir / f".sr-{os.getpid()}-{secrets.token_hex(6)}"
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            if (fn := getattr(os, "fchmod", None)) is not None:
                fn(fh.fileno(), 0o600)
            json.dump(
                {"schema": 1, "session_sha256": p.stem, "root_session_id": root_id},
                fh,
                sort_keys=True,
            )
            fh.write("\n")
            fh.flush()
        os.replace(tmp, p)
    except BaseException:
        if tmp.exists():
            tmp.unlink()
        raise


def _msg_sender(d: Mapping[str, Any]) -> str:
    if str(d.get("source") or "").upper() != "SYSTEM":
        return ""
    sv = d.get("sender")
    if isinstance(sv, str) and _SID_RE.fullmatch(sv.strip()):
        return sv.strip()
    m = _SN_RE.match(str(d.get("content") or d.get("text") or ""))
    return m.group(1) if m else ""


def _step0(p: Path) -> dict[str, Any] | None:
    if _is_path_link(p):
        return None
    try:
        with open(p, encoding="utf-8", errors="replace") as fh:
            raw = fh.readline().strip()
        d = json.loads(raw) if raw else None
        return d if isinstance(d, dict) and d and d.get("step_index", 0) == 0 else None
    except (OSError, ValueError):
        return None


def _line0(tp: Any) -> dict[str, Any] | None:
    if not isinstance(tp, (str, Path)) or not str(tp).strip():
        return None
    p = Path(tp)
    if (d := _step0(p)) is not None:
        return d
    if p.name == "transcript.jsonl":
        return _step0(p.with_name("transcript_full.jsonl"))
    return None


def _extract_root(obj: Any) -> str:
    if not isinstance(obj, Mapping):
        return ""
    for k in ("response", "conversationMetadata", "conversation", "metadata"):
        if isinstance(sub := obj.get(k), Mapping) and (r := _extract_root(sub)):
            return r
    return str(obj.get("rootConversationId") or "").strip()


def resolve_session_lineage(
    transcript_path: str | Path | None,
    session_id: str,
    *,
    state_dir: Path | None,
    ls_address: str | None = None,
    opener: Any = None,
) -> tuple[str, bool]:
    sid = str(session_id or "").strip()
    d0 = _line0(transcript_path)
    is_ue = bool(d0 and str(d0.get("source") or "").upper() == "USER_EXPLICIT")
    anc = ""
    miss = False
    if not is_ue and d0 and isinstance(transcript_path, (str, Path)):
        tp = Path(transcript_path)
        brain = (
            tp.parents[3]
            if len(tp.parts) >= 4
            and tp.parent.name == "logs"
            and tp.parents[1].name == ".system_generated"
            and not any(_is_path_link(x) for x in (tp, tp.parent, tp.parents[1], tp.parents[2]))
            and (not sid or tp.parents[2].name == sid)
            else None
        )
        seen = {x for x in (sid, tp.parents[2].name if brain else "") if x}
        cur = d0
        for _ in range(8):
            if brain is None:
                break
            pid = _msg_sender(cur)
            if not pid:
                miss = bool(anc)
                break
            if pid in seen:
                anc, miss = "", False
                break
            seen.add(pid)
            sib = brain / pid / ".system_generated" / "logs" / "transcript.jsonl"
            if any(_is_path_link(x) for x in (sib, sib.parent, sib.parents[1], sib.parents[2])):
                miss = bool(anc)
                break
            nd = _line0(sib)
            if not nd:
                miss = bool(anc)
                break
            if str(nd.get("source") or "").upper() == "USER_EXPLICIT":
                return pid, False
            anc, cur = pid, nd
    if not sid:
        return (anc, False) if (miss and anc) else ("", is_ue)
    if state_dir is not None:
        if cached := _read_session_root(state_dir, sid):
            return cached, (is_ue and cached == sid)
    addr = (ls_address if ls_address is not None else os.environ.get("ANTIGRAVITY_LS_ADDRESS", "")).strip()
    if addr:
        base = addr if addr.startswith(("http://", "https://")) else f"http://{addr}"
        hdrs = {"Content-Type": "application/json", "Connect-Protocol-Version": "1"}
        if csrf := os.environ.get("ANTIGRAVITY_CSRF_TOKEN", "").strip():
            hdrs["x-antigravity-csrf-token"] = csrf
        req = urllib.request.Request(
            f"{base.rstrip('/')}/product.v1.ConversationService/GetConversation",
            data=json.dumps({"conversationId": sid}).encode("utf-8"),
            headers=hdrs,
            method="POST",
        )
        try:
            res = (opener or urllib.request.urlopen)(req, timeout=0.3)
            with (res if hasattr(res, "__enter__") else contextlib.closing(res)) as resp:
                parsed = json.loads(resp.read().decode("utf-8", errors="replace") or "{}")
            if root_id := _extract_root(parsed):
                if state_dir is not None:
                    _save_session_root(state_dir, sid, root_id)
                return root_id, (is_ue and root_id == sid)
        except PermissionError:
            raise
        except Exception as exc:  # noqa: BLE001
            if callable(getattr(exc, "close", None)):
                with contextlib.suppress(Exception):
                    exc.close()
    return (anc, False) if (miss and anc) else (sid, is_ue)


def normalize_mcp_tool_name(name: str) -> str:
    c = str(name or "").strip().rsplit(":", 1)[-1].rsplit("__", 1)[-1]
    if not c.startswith("mcp_"):
        return c
    for sfx in _MCP_SFX:
        if c.endswith("_" + sfx):
            return sfx
    if c.count("_") >= 2:
        tail = c.split("_", 2)[2]
        if tail:
            return tail
    return c


def unwrap_mcp_call(
    tool_name: str, args: Any
) -> tuple[str, Any, str | None, str | None]:
    c = str(tool_name or "").strip()
    if c != "call_mcp_tool":
        return normalize_mcp_tool_name(c), args, None, None
    if not isinstance(args, Mapping):
        return c, {}, None, "invalid call_mcp_tool"
    rn = str(args.get("ToolName") or args.get("tool_name") or args.get("name") or "").strip()
    if not rn:
        return c, {}, None, "missing ToolName"
    ak = "arguments" if ("arguments" in args and "Arguments" not in args) else "Arguments"
    ra = args.get("Arguments") if "Arguments" in args else args.get("arguments")
    if isinstance(ra, str):
        try:
            ra = json.loads(ra)
        except ValueError:
            return rn, {}, ak, "malformed call_mcp_tool JSON"
    if ra is not None and not isinstance(ra, Mapping):
        return rn, {}, ak, "non-dict call_mcp_tool Arguments"
    return normalize_mcp_tool_name(rn), dict(ra or {}), ak, None


def _tokenize_shell(text: str, *, posix: bool = True) -> list[tuple[str, bool]]:
    out: list[tuple[str, bool]] = []
    buf: list[str] = []
    q = False
    i = 0
    n = len(text)

    def flush() -> None:
        nonlocal q
        if buf or q:
            out.append(("".join(buf), q))
            buf.clear()
            q = False

    while i < n:
        ch = text[i]
        if ch in " \t\r":
            flush()
            i += 1
        elif ch in "'\"":
            q = True
            qc = ch
            i += 1
            while i < n and text[i] != qc:
                if qc == '"' and posix and text[i] == "\\" and i + 1 < n and text[i + 1] in '"\\$`\n':
                    buf.append(text[i + 1])
                    i += 2
                else:
                    buf.append(text[i])
                    i += 1
            i += i < n
        elif ch == "\\" and posix and i + 1 < n:
            nxt = text[i + 1]
            if nxt in (" ", "\t", '"', "'", ";", "&", "|", ">", "<", "$", "`", "\n"):
                q = True
                buf.append(nxt)
                i += 2
            elif nxt == "\\":
                q = True
                buf.append("\\")
                i += 2
            else:
                buf.append("\\")
                i += 1
        elif ch in "\n;":
            flush()
            out.append((ch, False))
            i += 1
        elif ch in "&|":
            flush()
            op = (
                "&>"
                if ch == "&" and text[i + 1 : i + 2] == ">"
                else (ch * 2 if text[i + 1 : i + 2] == ch else ch)
            )
            out.append((op, False))
            i += len(op)
        elif ch == ">":
            fd = "".join(buf) if (not q and "".join(buf) in ("1", "2")) else ""
            if fd:
                buf.clear()
            else:
                flush()
            if text[i + 1 : i + 2] == "&":
                j = i + 2
                while j < n and text[j].isdigit():
                    j += 1
                out.append((fd + text[i:j], False))
                i = j
            else:
                op = ch + text[i + 1] if text[i + 1 : i + 2] in (">", "|") else ch
                out.append((fd + op, False))
                i += len(op)
        else:
            buf.append(ch)
            i += 1
    flush()
    return out


def _split_segs(pairs: Sequence[tuple[str, bool]]) -> list[list[tuple[str, bool]]]:
    segs: list[list[tuple[str, bool]]] = []
    cur: list[tuple[str, bool]] = []
    for t, q in pairs:
        if not q and t in _OPS:
            if cur:
                segs.append(cur)
                cur = []
        else:
            cur.append((t, q))
    if cur:
        segs.append(cur)
    return segs


def _has_redir(pairs: Sequence[tuple[str, bool]]) -> bool:
    return any(
        (not q) and not _FD_DUP_RE.match(t) and (t in _REDIR_OPS or bool(_REDIR_RE.match(t)))
        for t, q in pairs
    )


def _uk_pairs(argv: Any) -> list[tuple[str, bool]]:
    if isinstance(argv, str):
        ps = _tokenize_shell(argv)
    elif argv and isinstance(argv[0], tuple):
        ps = list(argv)
    else:
        ps = [(str(a), True) for a in argv]
    for _ in range(16):
        while ps and not ps[0][1] and _ENV_ASSIGN_RE.match(ps[0][0]):
            ps = ps[1:]
        if not ps:
            break
        tk = [t for t, _ in ps]
        ex = _cmd(tk[0])
        i = 1
        inl: list[tuple[str, bool]] | None = None
        n = len(tk)
        if ex == "env":
            rem: list[tuple[str, bool]] = []
            while i < n and ((t := tk[i])[:1] == "-" or ("=" in t and t[:1] != "=")):
                if t in ("-u", "--unset", "-C", "--chdir"):
                    i += 2
                elif t in ("-S", "--split-string") and i + 1 < n:
                    rem = _tokenize_shell(tk[i + 1])
                    i += 2
                    break
                else:
                    i += 1
            ps = rem + ps[i:]
            continue
        if ex in _SH:
            while i < n and (t := tk[i]) != "--":
                if t in ("-o", "+o"):
                    i += 2
                elif t[:1] == "-" and t[:2] != "--" and "c" in t[1:] and i + 1 < n:
                    inl = _tokenize_shell(tk[i + 1])
                    break
                elif len(t) > 1 and t[0] in "-+":
                    i += 1
                else:
                    break
        elif ex in _PW:
            while i < n and (lo := tk[i].lower())[:1] == "-":
                if lo in ("-command", "-c") and i + 1 < n:
                    cmd_str = tk[i + 1] if i + 2 == n else " ".join(tk[i + 1 :])
                    inl = _tokenize_shell(cmd_str, posix=False)
                    break
                if lo in ("-file", "-f"):
                    i += 1
                    break
                i += (
                    2
                    if lo
                    in (
                        "-executionpolicy",
                        "-ep",
                        "-windowstyle",
                        "-w",
                        "-outputformat",
                        "-of",
                        "-inputformat",
                        "-if",
                    )
                    else 1
                )
            if inl is None and i + 1 == n and (ps[i][1] or " " in tk[i]):
                inl = _tokenize_shell(tk[i], posix=False)
        elif ex == "cmd":
            while i < n and (lo := tk[i].lower())[:1] == "/":
                if lo in ("/c", "/k") and i + 1 < n:
                    inl = _tokenize_shell(tk[i + 1], posix=False) if i + 2 == n else ps[i + 1 :]
                    break
                if lo.startswith(("/c", "/k")) and len(lo) > 2:
                    rest = tk[i][2:]
                    inl = (
                        _tokenize_shell(rest, posix=False)
                        if i + 1 == n
                        else [*_tokenize_shell(rest, posix=False), *ps[i + 1 :]]
                    )
                    break
                i += 1
        elif _PY_RE.match(ex):
            while i < n and (t := tk[i]) != "--":
                if t in ("-W", "-X"):
                    i += 2
                elif t == "-m" and tk[i + 1 : i + 2] == ["core.cli"]:
                    inl = [("pr-gate", False), *ps[i + 2 :]]
                    break
                elif t in ("-c", "-m"):
                    return ps
                elif t[:1] == "-":
                    i += 1
                else:
                    break
        else:
            break
        if inl is None:
            if i < n and tk[i] == "--" and ex not in _PW and ex != "cmd":
                i += 1
            if i >= n:
                break
            ps = ps[i:]
        else:
            ps = inl
    return ps


def _gsub(tk: Sequence[str]) -> tuple[str, list[str], str | None]:
    i = 1
    d = None
    while i < len(tk):
        t = tk[i]
        if t == "-C" and i + 1 < len(tk):
            d = tk[i + 1]
            i += 2
        elif t[:2] == "-C" and len(t) > 2:
            d = t[2:]
            i += 1
        elif t in ("-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--exec-path"):
            i += 2
        elif t[:1] == "-":
            i += 1
        else:
            return t.lower(), list(tk[i + 1 :]), d
    return "", [], d


def _is_cmd_mut(tk: Sequence[str], has_redirect: bool = False) -> bool:
    if has_redirect or not tk:
        return has_redirect
    idx = 0
    while idx < len(tk) and _ENV_ASSIGN_RE.match(tk[idx]):
        idx += 1
    if idx >= len(tk):
        return False
    tk = tk[idx:]
    c = _cmd(tk[0])
    if c in _MC or (c in ("sed", "perl", "awk") and any(a[:2] == "-i" for a in tk[1:])):
        return True
    if c == "git":
        return _gsub(tk)[0] in _MG
    if _PY_RE.match(c) and "-c" in tk[1:]:
        joined = " ".join(tk)
        return any(k in joined for k in "write open( unlink rmdir mkdir replace( rename( rmtree chmod".split())
    return c in ("node", "ruby", "perl") and any(f in tk[1:] for f in ("-e", "-p"))


def _expand_home_vars(raw: str) -> str:
    s = raw.strip().strip("\"'")
    if not s:
        return ""
    home = str(Path.home())
    s = re.sub(r"\$\{HOME\}|\$HOME(?=$|[\\/])", lambda _m: home, s)
    s = re.sub(r"\$env:USERPROFILE(?=$|[\\/])", lambda _m: home, s, flags=re.I)
    return re.sub(r"%USERPROFILE%", lambda _m: home, s, flags=re.I)


def _is_dg_plugin_protected_path(raw: str, cwd: str | None, gh: str) -> bool:
    s = raw.strip().strip("\"'")
    if not s or (s.startswith("-") and "=" not in s):
        return False
    items = [s, s.split("=", 1)[1].strip().strip("\"'")] if "=" in s and not s.startswith("/") else [s]
    base = Path(cwd) if cwd else None
    for it in items:
        if not it or it.startswith("-"):
            continue
        expanded = _expand_home_vars(it)
        if not expanded:
            continue
        slash = re.sub(r"/+", "/", expanded.replace("\\", "/"))
        rel_norm = posixpath.normpath(slash).lower().rstrip("/")
        if _GC_RE.search(rel_norm):
            return True
        ap_lo = _ap(slash, base).lower()
        if _GC_RE.search(ap_lo) or ap_lo == gh or ap_lo.startswith(gh + "/"):
            return True
    return False


def _sec_hit(raw: str, sh: str) -> str | None:
    s = raw.strip().strip("\"'")
    items = [s]
    if "=" in s and not s.startswith("/"):
        items.append(s.split("=", 1)[1].strip().strip("\"'"))
    if s.startswith("-") and ":" in s:
        items.append(s.split(":", 1)[1].strip().strip("\"'"))
    for it in items:
        if not it:
            continue
        lo = re.sub(r"/+", "/", _n(_expand_home_vars(it)))
        if (
            lo in ("~/.ssh", ".ssh")
            or lo.startswith(("~/.ssh/", ".ssh/"))
            or "/.ssh/" in lo
            or lo.endswith("/.ssh")
            or (sh and (lo == sh or lo.startswith(sh + "/")))
        ):
            return "~/.ssh/**"
        b = lo.rstrip("/").rsplit("/", 1)[-1]
        if b == ".env" or (b.startswith(".env.") and b not in _EOK):
            return ".env"
        if len(b) > 4 and b.endswith((".pem", ".key")):
            return "*" + b[-4:]
        for m in _DG_SUB_RE.finditer(lo):
            sub_raw = (m.group(1) or "").strip("/")
            sub = posixpath.normpath(sub_raw) if sub_raw else ""
            if (
                sub in ("", ".", ".env", ".gitignore", "rules", "*", "**")
                or (sub.startswith(".env.") and sub not in _EOK)
            ):
                return f".delivery-gate/{sub}" if sub not in ("", ".") else ".delivery-gate"
    return None


def _abs(raw: str, cwd: str | None) -> Path:
    norm_raw = raw.replace("\\", "/") if raw.startswith(("~/", "~\\")) else raw
    try:
        p = Path(norm_raw).expanduser()
    except RuntimeError:
        p = Path(norm_raw)
    joined = (Path(cwd) / p) if (not p.is_absolute() and cwd) else p
    return Path(os.path.normpath(str(joined)))


def _paths(a: Mapping[str, Any]) -> list[str]:
    out = [str(a[k]) for k in _PK if isinstance(a.get(k), str) and a[k].strip()]
    for lk in ("paths", "Includes", "includes"):
        v = a.get(lk)
        if isinstance(v, Sequence) and not isinstance(v, (str, bytes)):
            out.extend(str(p) for p in v if isinstance(p, str) and p.strip())
        elif isinstance(v, str) and v.strip():
            out.append(v)
    return out


def _walk(start: Path, *, git_only: bool = False) -> Path | None:
    d = start if start.is_dir() else start.parent
    while True:
        if not git_only and (
            _is_path_link(d / ".delivery-gate")
            or (d / ".delivery-gate" / "config.json").exists()
            or _is_path_link(d / ".delivery-gate" / "config.json")
        ):
            return d
        if (d / ".git").exists() or _is_path_link(d / ".git"):
            return d
        if d.parent == d:
            return None
        d = d.parent


def _target_root(ts: str, a: Mapping[str, Any], cwd: str | None) -> Path | None:
    for k in ("project_root", "project"):
        if isinstance(v := a.get(k), str) and (s := v.strip()):
            if not (k == "project" and _REPO_RE.fullmatch(s) and not Path(s).exists()):
                return _walk(_abs(s, cwd))
    ps = _paths(a)
    if ps:
        for p in ps:
            if r := _walk(_abs(p, cwd)):
                return r
        return _walk(Path(cwd)) if cwd else None
    toks = next(
        (
            [str(x) for x in v]
            for k in ("argv", "command", "cmd")
            if isinstance(v := a.get(k), Sequence) and not isinstance(v, (str, bytes))
        ),
        [],
    )
    if not toks:
        raw = next(
            (
                v
                for k in ("CommandLine", "commandLine", "command", "cmd")
                if isinstance(v := a.get(k), str) and v.strip()
            ),
            "",
        )
        if raw:
            toks = [t for t, _ in _tokenize_shell(raw)]
    gd = ""
    for i, t in enumerate(toks):
        if t == "-C" and i > 0 and _cmd(toks[i - 1]) == "git" and i + 1 < len(toks):
            gd = toks[i + 1].strip()
    if gd:
        return _walk(_abs(gd, cwd))
    return _walk(Path(cwd)) if cwd else None


def _is_trust_cli_command(tk: Sequence[str]) -> str | None:
    if not tk or _cmd(tk[0]) not in ("delivery-gate", "pr-gate"):
        return None
    pos: list[str] = []
    has_source_flag = False
    value_flags = {
        "--format",
        "--source",
        "--name",
        "--ref",
        "--version",
        "--project-root",
        "--repo",
        "--session",
        "--slot",
        "--staging-base",
        "--harness",
        "--apps",
        "--preset-file",
        "-o",
        "--output",
    }
    i = 1
    while i < len(tk):
        tok = tk[i]
        if tok == "--":
            break
        if tok == "--source" or tok.startswith("--source="):
            has_source_flag = True
        if tok in value_flags:
            i += 2
            continue
        if not tok.startswith("-"):
            pos.append(tok.lower())
        i += 1
    if not pos:
        return None
    sub = pos[0]
    act = pos[1] if len(pos) > 1 else ""
    act2 = pos[2] if len(pos) > 2 else ""
    if sub == "setup" and has_source_flag:
        return "confirm trust-mutating delivery-gate setup --source"
    if sub == "app" and act == "source" and act2 in ("add", "remove"):
        return f"confirm trust-mutating delivery-gate app source {act2}"
    if sub == "app" and act in ("install", "update", "remove", "register"):
        return f"confirm trust-mutating delivery-gate app {act}"
    if sub == "preset" and act in ("import", "update"):
        return f"confirm trust-mutating delivery-gate preset {act}"
    if sub == "upgrade":
        return "confirm trust-mutating delivery-gate upgrade"
    return None


def _is_dgh_protected_write(
    raw: str, cwd: str | None, home_dir: Path, state_dir: Path
) -> bool:
    s = raw.strip().strip("\"'")
    if not s or s.startswith("-"):
        return False
    lo = _n(s)
    hd = _ap(str(home_dir)).lower()
    sd = _ap(str(state_dir)).lower()
    base = Path(cwd) if cwd else None
    ap_lo = _ap(s, base).lower()

    if "delivery_gate_home" in lo or "pr_gate_state_dir" in lo:
        return True
    if _in_dir(ap_lo, hd) or (len(hd) > 3 and hd in lo):
        return True
    if _in_dir(ap_lo, sd) or (len(sd) > 3 and sd in lo):
        return True
    return False


def _recovery_hint(text: str) -> str:
    msg = str(text or "").strip()
    hints: list[str] = []
    if (
        "TAMPER_DETECTED" in msg
        and "delivery-gate app update" not in msg
        and "delivery-gate app register" not in msg
    ):
        hints.append(
            "recover: run 'delivery-gate app update <name>', "
            "'delivery-gate app register <src> --name <name> --confirm-owner', "
            "or 'delivery-gate preset update <provider>/<name>'"
        )
    if (
        "BLOCKED_INFRA" in msg
        and "delivery-gate setup" not in msg
        and "delivery-gate app install" not in msg
    ):
        hints.append("recover: run 'delivery-gate setup' or 'delivery-gate app install <name>'")
    return f"{msg} ({'; '.join(hints)})" if hints else msg


def _merge_decision(cur: dict[str, Any], nxt: dict[str, Any] | None) -> dict[str, Any]:
    if not nxt:
        return cur
    nxt_act = str(nxt.get("decision") or nxt.get("action") or "allow")
    cur_act = str(cur.get("decision") or cur.get("action") or "allow")
    if _RANK.get(nxt_act, 0) > _RANK.get(cur_act, 0):
        merged = dict(nxt)
        if nxt_act == "ask":
            merged["decision"] = "force_ask"
        elif nxt_act == "rewrite":
            merged["decision"] = "allow"
            if merged.get("action") == "rewrite":
                merged.pop("action", None)
        if cur.get("overwrite") and not merged.get("overwrite"):
            merged["overwrite"] = cur["overwrite"]
        return merged
    if nxt.get("overwrite") and not cur.get("overwrite"):
        out = dict(cur)
        out["overwrite"] = nxt["overwrite"]
        return out
    return cur


def _translate_layer_b(
    dec_b: Mapping[str, Any],
    *,
    tn: str,
    ea: Mapping[str, Any],
    ak: str | None,
) -> dict[str, Any]:
    out = dict(dec_b)
    rw_args = out.pop("rewritten_args", None)
    rw_cmd = out.pop("rewritten_command", None)
    ow: dict[str, Any] = (
        dict(out["overwrite"]) if isinstance(out.get("overwrite"), Mapping) else {}
    )
    if isinstance(rw_args, Mapping) and rw_args:
        if tn == "call_mcp_tool":
            wrap_key = ak or "Arguments"
            inner = dict(ow[wrap_key]) if isinstance(ow.get(wrap_key), Mapping) else dict(ea)
            inner.update(rw_args)
            ow[wrap_key] = inner
        else:
            merged_args = dict(ea)
            merged_args.update(ow)
            merged_args.update(rw_args)
            ow = merged_args
    if isinstance(rw_cmd, str) and rw_cmd.strip():
        cmd_key = next(
            (
                k
                for k in ("CommandLine", "commandLine", "command", "cmd")
                if isinstance(ea.get(k), str)
            ),
            "CommandLine" if tn == "run_command" else "command",
        )
        if tn == "call_mcp_tool":
            wrap_key = ak or "Arguments"
            inner = dict(ow[wrap_key]) if isinstance(ow.get(wrap_key), Mapping) else dict(ea)
            inner[cmd_key] = rw_cmd
            ow[wrap_key] = inner
        else:
            ow[cmd_key] = rw_cmd
    if ow:
        out["overwrite"] = ow
    return out


def _eval_layer_a(
    tn: str,
    ts: str,
    ea: Mapping[str, Any],
    ak: str | None,
    *,
    cwd: str | None,
    root_sid: str,
    home_dir: Path,
    state_dir: Path,
    has_cfg: bool = False,
) -> dict[str, Any]:
    del tn, ak, root_sid
    dec: dict[str, Any] = {"decision": "allow"}
    sh = _n(Path.home() / ".ssh").rstrip("/")
    gh = _n(Path.home() / ".gemini" / "config" / "plugins" / "delivery-gate").rstrip("/")
    ps = _paths(ea)

    # Raw command tokens/strings
    rt = next(
        (
            [str(x) for x in v]
            for k in ("argv", "command", "cmd")
            if isinstance(v := ea.get(k), Sequence) and not isinstance(v, (str, bytes))
        ),
        [],
    )
    rc = (
        ""
        if rt
        else next(
            (
                v
                for k in ("CommandLine", "commandLine", "command", "cmd")
                if isinstance(v := ea.get(k), str) and v.strip()
            ),
            "",
        )
    )
    segs: list[list[tuple[str, bool]]] = (
        _split_segs(_tokenize_shell(rc)) if rc else ([[(a, True) for a in rt]] if rt else [])
    )

    # Path-arg checks
    for p in ps:
        if hit := _sec_hit(p, sh):
            return {"decision": "deny", "reason": f"secret ({hit})"}
        if ts in _MT:
            if _is_dg_plugin_protected_path(p, cwd, gh):
                return {"decision": "deny", "reason": "~/.gemini/config/plugins/delivery-gate/** protected"}
            if not has_cfg and _is_dgh_protected_write(p, cwd, home_dir, state_dir):
                return {"decision": "deny", "reason": "protected: $DELIVERY_GATE_HOME/**"}

    # Command segment checks (with wrapper unwrapping)
    def _eval_seg(sp: Sequence[tuple[str, bool]]) -> dict[str, Any] | None:
        kp = _uk_pairs(sp)
        if any((not q) and t in _OPS for t, q in kp):
            sub_dec: dict[str, Any] = {"decision": "allow"}
            for sub in _split_segs(kp):
                res = _eval_seg(sub)
                if res and res.get("decision") == "deny":
                    return res
                sub_dec = _merge_decision(sub_dec, res)
            return sub_dec
        if not kp:
            return None
        toks = [t for t, _ in kp]
        has_red = _has_redir(kp) or _has_redir(sp)
        mut = ts in _MT or (ts == "run_command" and _is_cmd_mut(toks, has_red))
        all_toks = list(dict.fromkeys([*toks, *(t for t, _ in sp)]))
        for tok in all_toks:
            if hit := _sec_hit(tok, sh):
                return {"decision": "deny", "reason": f"secret ({hit})"}
            if mut:
                if _is_dg_plugin_protected_path(tok, cwd, gh):
                    return {"decision": "deny", "reason": "~/.gemini/config/plugins/delivery-gate/** protected"}
                if not has_cfg and _is_dgh_protected_write(tok, cwd, home_dir, state_dir):
                    return {"decision": "deny", "reason": "protected: $DELIVERY_GATE_HOME/**"}
        if ts == "run_command" and toks:
            ex = _cmd(toks[0])
            if ex in _REP:
                return {"decision": "force_ask", "reason": f"confirm host tool '{ex}'"}
        if trust_reason := _is_trust_cli_command(toks):
            return {"decision": "force_ask", "reason": trust_reason}
        return None

    for seg in segs:
        seg_res = _eval_seg(seg)
        if seg_res and seg_res.get("decision") == "deny":
            return seg_res
        dec = _merge_decision(dec, seg_res)

    return dec


_DEFAULT_DG_GUARD_TIMEOUT = 30
_MIN_DG_GUARD_TIMEOUT = 5
_MAX_DG_GUARD_TIMEOUT = 120


def _dg_guard_timeout() -> int:
    raw = (os.environ.get("DELIVERY_GATE_GUARD_TIMEOUT") or "").strip()
    if not raw:
        return _DEFAULT_DG_GUARD_TIMEOUT
    try:
        val = int(float(raw))
    except ValueError:
        return _DEFAULT_DG_GUARD_TIMEOUT
    return max(_MIN_DG_GUARD_TIMEOUT, min(_MAX_DG_GUARD_TIMEOUT, val))


def _run_dg_guard(
    dg_bin: str,
    subcmd: str,
    payload: Mapping[str, Any],
    *,
    runner: Callable[..., Any] | None = None,
) -> dict[str, Any]:
    cmd = [dg_bin, "guard", subcmd, "--stdin-json", "--json"]
    inp = json.dumps(payload, ensure_ascii=False)
    timeout = _dg_guard_timeout()
    if runner is not None:
        proc = runner(cmd, input=inp, capture_output=True, text=True, timeout=timeout, check=False)
    else:
        proc = subprocess.run(
            cmd,
            input=inp,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
            check=False,
        )
    if proc.returncode != 0:
        raise RuntimeError((proc.stderr or proc.stdout or f"exit {proc.returncode}").strip())
    data = json.loads(proc.stdout.strip() or "{}")
    if not isinstance(data, dict):
        raise ValueError("guard response must be JSON object")
    return data


def _has_dg_cfg(rt: Path | None) -> bool:
    return bool(
        rt
        and (
            _is_path_link(rt / ".delivery-gate")
            or (rt / ".delivery-gate" / "config.json").exists()
            or _is_path_link(rt / ".delivery-gate" / "config.json")
        )
    )


def _is_pr_gate_required(rt: Path | None) -> bool:
    if not _has_dg_cfg(rt) or rt is None:
        return False
    dg = rt / ".delivery-gate"
    cfg = dg / "config.json"
    if _is_path_link(dg) or _is_path_link(cfg):
        return True
    try:
        data = json.loads(cfg.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return True
    if isinstance(data, dict) and data.get("pr_gate_required") is False:
        return False
    return True


def handle_pre_tool(
    payload: dict[str, Any],
    *,
    host_os: str | None = None,
    dg_runner: Callable[..., Any] | None = None,
    dg_bin: str | None = None,
) -> dict[str, Any]:
    del host_os
    tc = payload.get("toolCall")
    if (
        not isinstance(tc, dict)
        or not str(tc.get("name") or "").strip()
        or (tc.get("args") is not None and not isinstance(tc.get("args"), dict))
    ):
        return {"decision": "deny", "reason": "guard failed closed: invalid toolCall"}

    tn = str(tc["name"]).strip()
    args = dict(tc.get("args") or {})

    ts, uw, ak, err = unwrap_mcp_call(tn, args)
    if err is not None:
        return {"decision": "deny", "reason": err}
    ea = dict(uw) if isinstance(uw, Mapping) else args

    sid = str(payload.get("conversationId") or payload.get("sessionId") or "").strip()
    cwd = payload["cwd"] if isinstance(payload.get("cwd"), str) and payload["cwd"].strip() else None
    home_dir, state_dir = _resolve_dg_env()
    root_sid, is_coord = resolve_session_lineage(
        payload.get("transcriptPath"), sid, state_dir=state_dir
    )

    rt = _target_root(ts, ea, cwd)
    has_cfg = _has_dg_cfg(rt)

    if _is_pr_gate_required(rt):
        if tn == "swarm":
            act = str(args.get("action") or args.get("Action") or "").strip().lower()
            ws = str(args.get("workspace") or args.get("Workspace") or "inherit").strip().lower()
            if act == "add" and ws in ("share", "branch"):
                return {"decision": "deny", "reason": "swarm workspace must be 'inherit'"}
        elif tn == "invoke_subagent":
            ws = str(args.get("Workspace") or args.get("workspace") or "inherit").strip().lower()
            if ws in ("share", "branch"):
                return {"decision": "deny", "reason": "invoke_subagent Workspace must be 'inherit'"}

    dec_a = _eval_layer_a(
        tn,
        ts,
        ea,
        ak,
        cwd=cwd,
        root_sid=root_sid,
        home_dir=home_dir,
        state_dir=state_dir,
        has_cfg=has_cfg,
    )
    if dec_a.get("decision") == "deny":
        return dec_a

    if has_cfg:
        resolved_bin = dg_bin or resolve_delivery_gate_bin()
        if not resolved_bin:
            if ts not in _RO:
                return {
                    "decision": "deny",
                    "reason": _recovery_hint("BLOCKED_INFRA: delivery-gate binary missing for Layer B"),
                }
        else:
            layer_b_payload = {
                **payload,
                "session_id": sid,
                "root_session_id": root_sid,
                "is_coordinator": is_coord,
                "project_root": str(rt),
                "home_dir": str(home_dir),
                "state_dir": str(state_dir),
            }
            try:
                dec_b = _run_dg_guard(resolved_bin, "check", layer_b_payload, runner=dg_runner)
                if isinstance(dec_b.get("reason"), str) and dec_b["reason"]:
                    dec_b["reason"] = _recovery_hint(dec_b["reason"])
                dec_a = _merge_decision(dec_a, _translate_layer_b(dec_b, tn=tn, ea=ea, ak=ak))
            except Exception as exc:  # noqa: BLE001
                if ts not in _RO:
                    return {
                        "decision": "deny",
                        "reason": _recovery_hint(f"Layer B guard error: {exc}"),
                    }

    return dec_a


def handle_stop(
    payload: dict[str, Any],
    *,
    dg_runner: Callable[..., Any] | None = None,
    dg_bin: str | None = None,
) -> dict[str, Any]:
    if payload.get("fullyIdle") is False or payload.get("continuationActive"):
        return {}
    sid = _s(payload.get("conversationId") or payload.get("sessionId"))
    if not sid:
        return {}
    home_dir, state_dir = _resolve_dg_env()
    tp = (
        payload.get("transcriptPath")
        or payload.get("fullTranscriptPath")
        or payload.get("transcriptFullPath")
    )
    eff = resolve_session_lineage(tp, sid, state_dir=state_dir)[0] or sid
    cwd = payload["cwd"] if isinstance(payload.get("cwd"), str) and payload["cwd"].strip() else None
    rt = _target_root("", payload, cwd)
    has_cfg = _has_dg_cfg(rt)
    resolved_bin = dg_bin or resolve_delivery_gate_bin()
    if not resolved_bin:
        if has_cfg:
            return {
                "decision": "continue",
                "reason": _recovery_hint("BLOCKED_INFRA: delivery-gate binary missing for Layer B"),
            }
        return {}
    try:
        return _run_dg_guard(
            resolved_bin,
            "stop",
            {
                **payload,
                "session_id": sid,
                "root_session_id": eff,
                "home_dir": str(home_dir),
                "state_dir": str(state_dir),
            },
            runner=dg_runner,
        )
    except Exception as exc:  # noqa: BLE001
        if has_cfg:
            return {
                "decision": "continue",
                "reason": _recovery_hint(f"Layer B guard error: {exc}"),
            }
        return {}


def evaluate_hook(
    payload: Any,
    *,
    host_os: str | None = None,
    dg_runner: Callable[..., Any] | None = None,
    dg_bin: str | None = None,
) -> dict[str, Any]:
    if not isinstance(payload, dict):
        return {"decision": "deny", "reason": "guard failed closed: invalid payload"}
    if "toolCall" in payload:
        return handle_pre_tool(payload, host_os=host_os, dg_runner=dg_runner, dg_bin=dg_bin)
    return handle_stop(payload, dg_runner=dg_runner, dg_bin=dg_bin)


def main() -> int:
    try:
        raw = sys.stdin.buffer.read().decode("utf-8", errors="replace").strip()
        res = (
            evaluate_hook(json.loads(raw))
            if raw
            else {"decision": "deny", "reason": "empty stdin"}
        )
    except BaseException as exc:  # noqa: BLE001
        if isinstance(exc, (KeyboardInterrupt, SystemExit)):
            raise
        sys.stderr.write(f"[delivery-gate-guard] {type(exc).__name__}: {exc}\n")
        res = {"decision": "deny", "reason": f"guard failed closed ({type(exc).__name__})"}
    sys.stdout.write(json.dumps(res, ensure_ascii=False) + "\n")
    sys.stdout.flush()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
