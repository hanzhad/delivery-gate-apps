"""Pure stdlib agent-devcontainers-orchestrator WorkspacePort and guard app (api_version: 1)."""

from __future__ import annotations

import hashlib
import json
import os
import posixpath
import re
import secrets
import shlex
import shutil
import subprocess
import sys
from pathlib import Path, PurePath, PurePosixPath
from typing import Any, Callable, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

_DE = "devcontainer-orchestrator"
_MK = ("/ideaprojects/", "/projects/", "/repos/", "/workspace/", "/workspaces/")
_BP = re.compile(r"^(?://wsl(?:\.localhost|\$)|/mnt/[a-zA-Z]/)", re.I)
_WD = re.compile(r"^[a-zA-Z]:")
_OR = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$")
_CN = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.-]*$")
_H64 = re.compile(r"\b[0-9a-fA-F]{64}\b")
_SHA40_RE = re.compile(r"^[0-9a-fA-F]{40}$")
_LT = re.compile(
    r'(["\']?lease_token["\']?\s*[:=]\s*["\']?)([0-9a-fA-F]{64}|[^\s"\',}]+)(["\']?)',
    re.I,
)
_SAFE_TOK = re.compile(r"[^A-Za-z0-9._-]+")
_HUNK_RE = re.compile(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")
_GIT_HDR_RE = re.compile(r'^diff --git ("(?:[^"\\]|\\.)*"|a/.+?) ("(?:[^"\\]|\\.)*"|b/.+)$')
_TRANSPORTS = frozenset({"local", "docker", "wsl", "ssh"})
_WSL_ERR = (
    "dockerdesktoplinuxengine",
    "cannot connect to the docker daemon",
    "the system cannot find the file specified",
)
_STATE_MAP = {
    "active": "active",
    "creating": "active",
    "parked": "parked",
    "releasing": "released",
    "evicting": "released",
    "removed": "released",
    "failed": "released",
}
_PROTECTED_PATH_TOKENS = (
    "/run/devcontainer-orchestrator", "/orchestrator.sock", "/agent-devcontainers-tokens",
    "/state/leases/", "/state/signing/", "/state/auth/", "/.devcontainer/agent-devcontainer/agent.env",
)
_PROTECTED_TOKENS = (*_PROTECTED_PATH_TOKENS, "orchestrator.sock", "container_signing")
_MAX_DC_FILES, _MAX_DC_BYTES = 256, 1 << 20
_CONFIG_SOURCES = frozenset(("auto", "local", "remote"))
_GENERIC_HOLDERS = frozenset("agent worker coordinator subagent user default owner main assistant".split())
_RO_SEARCH_LIST_TOOLS = frozenset("read_file grep_search find_by_name list_dir slot_read slot_grep slot_glob read grep glob".split())
_SLOT_MCP_BIND_TOOLS = frozenset((
    "acquire",
    "resume",
    "park",
    "release",
    "slot_acquire",
    "slot_resume",
    "slot_park",
    "slot_release",
))
_SLOT_COORD_MUT_TOOLS = frozenset(("slot_write", "slot_edit", "slot_put", "write", "edit", "put"))
_SLOT_EXEC_TOOLS = frozenset(("slot_exec", "exec"))
_CMD_ARG_KEYS = ("CommandLine", "commandLine", "command", "cmd", "argv")
_MUTATING_CMDS = frozenset(
    "rm mv cp tee chmod chown ln touch mkdir rmdir truncate dd install patch mktemp".split()
)
_MUTATING_GIT = frozenset(
    "add commit apply checkout switch restore reset clean rebase merge cherry-pick revert rm mv push".split()
)
_REDIR_OPS = frozenset((">", ">>", ">|", "&>", "1>", "2>", "1>>", "2>>"))
_REDIR_PREFIX_RE = re.compile(r"^(?:[12]?(?:>>|>\|)|&>>?|[12]?>)(\S.*)$")
_FD_DUP_RE = re.compile(r"^[12]?>&\d+$")
_SHELL_OPS = frozenset(("&&", "||", ";", "|", "&", "\n"))
_SHELL_BINS = frozenset(("sh", "bash", "dash", "zsh"))
_PY_BIN_RE = re.compile(r"^python(?:3(?:\.\d+)?)?(?:\.exe)?$", re.I)
_PATH_KEYS = (
    "TargetFile",
    "target_file",
    "AbsolutePath",
    "Path",
    "path",
    "file_path",
    "DirectoryPath",
    "SearchPath",
    "target_path",
    "destination",
    "dest",
    "source",
    "src",
)


def _sha256_str(text: str) -> str:
    return hashlib.sha256(text.encode("utf-8")).hexdigest() if text else ""


def _is_path_link(path: Path) -> bool:
    return path.is_symlink() or bool(getattr(path, "is_junction", lambda: False)())


def _redact(text: str, secret: str | None = None) -> str:
    out = text.replace(secret, "[REDACTED]") if secret else text
    return _H64.sub("[REDACTED]", _LT.sub(r"\1[REDACTED]\3", out))


def _norm_lower(path: Any) -> str:
    return str(path).replace("\\", "/").rstrip("/").lower()


def _norm_path(path: str) -> str:
    return re.sub(r"^(?:\./)+", "", path.replace("\\", "/").strip()).lstrip("/")


def _validate_git_arg(value: Any, name: str) -> str:
    if not isinstance(value, str) or not value:
        raise ValueError(f"invalid {name}: must be a non-empty string")
    if value.startswith("-"):
        raise ValueError(f"invalid {name}: leading '-' disallowed")
    if any(ch == "\x00" or ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in value):
        raise ValueError(f"invalid {name}: whitespace or control characters disallowed")
    return value


def _unquote_git_path(raw: str, strip_ab: bool = True) -> str:
    text = raw.strip().split("\t", 1)[0]
    if len(text) >= 2 and text[0] == '"' and text[-1] == '"':
        esc = {b"a": b"\a", b"b": b"\b", b"f": b"\f", b"n": b"\n", b"r": b"\r", b"t": b"\t", b"v": b"\v", b"\\": b"\\", b'"': b'"'}
        text = re.sub(
            rb'\\([0-7]{3}|[abfnrtv"\\])',
            lambda m: bytes([int(m.group(1), 8)]) if m.group(1)[:1].isdigit() else esc[m.group(1)],
            text[1:-1].encode("utf-8"),
        ).decode("utf-8", errors="replace")
    return text[2:] if strip_ab and text.startswith(("a/", "b/")) else text


def _parse_commit_log(stdout: str) -> list[dict[str, Any]]:
    commits: list[dict[str, Any]] = []
    for rec in stdout.split("\x1e"):
        if not rec:
            continue
        parts = rec.split("\x1f", 2)
        if len(parts) < 3:
            continue
        sha = parts[0].strip()
        if sha:
            commits.append({
                "sha": sha,
                "message": parts[2].rstrip("\r\n"),
                "parents": [p for p in parts[1].split() if p],
            })
    return commits


def _parse_unified_diff(diff_text: str) -> list[dict[str, Any]]:
    lines = (diff_text[:-1] if diff_text.endswith("\n") else diff_text).split("\n") if diff_text else []
    files, cur, in_hunk, old_rem, new_rem = [], None, False, 0, 0

    def push(ho: str = "", hn: str = "") -> dict[str, Any]:
        nonlocal cur, in_hunk, old_rem, new_rem
        if cur and (path := cur["new"] or cur["old"] or cur["hn"] or cur["ho"]):
            files.append({
                "path": _norm_path(path),
                "additions": cur["add"],
                "deletions": cur["del"],
                "added_bytes": cur["bytes"],
                "status": cur["st"],
                "previous_path": _norm_path(cur["prev"]) if cur["prev"] else None,
                "patch": "\n".join(cur["lines"]),
            })
        in_hunk, old_rem, new_rem = False, 0, 0
        cur = {"ho": ho, "hn": hn, "old": "", "new": "", "prev": None, "st": "modified", "add": 0, "del": 0, "bytes": 0, "lines": []}
        return cur

    for line in lines:
        if line.startswith("diff --git "):
            m = _GIT_HDR_RE.match(line)
            push(_unquote_git_path(m.group(1)) if m else "", _unquote_git_path(m.group(2)) if m else "")["lines"].append(line)
        elif line.startswith("@@ ") and cur is not None:
            hm = _HUNK_RE.match(line)
            old_rem = int(hm.group(2)) if hm and hm.group(2) is not None else 1
            new_rem = int(hm.group(4)) if hm and hm.group(4) is not None else 1
            in_hunk = True
            cur["lines"].append(line)
        elif in_hunk and cur is not None:
            cur["lines"].append(line)
            if line.startswith("+"):
                cur["add"], cur["bytes"], new_rem = cur["add"] + 1, cur["bytes"] + len(line[1:].encode("utf-8")), new_rem - 1
            elif line.startswith("-"):
                cur["del"], old_rem = cur["del"] + 1, old_rem - 1
            elif line.startswith(" ") or line == "":
                old_rem, new_rem = old_rem - 1, new_rem - 1
            in_hunk = old_rem > 0 or new_rem > 0
        elif line.startswith("--- "):
            rec = push() if (cur is None or any(l.startswith(("@@ ", "--- ")) for l in cur["lines"])) else cur
            raw = line[4:].strip()
            rec["old"] = "" if raw.startswith("/dev/null") else _unquote_git_path(raw)
            rec["lines"].append(line)
        elif cur is not None:
            cur["lines"].append(line)
            if line.startswith("+++ "):
                raw = line[4:].strip()
                if raw.startswith("/dev/null"):
                    cur["st"] = "removed"
                else:
                    cur["new"] = _unquote_git_path(raw)
            elif line.startswith(("new file mode ", "deleted file mode ")):
                cur["st"] = "added" if line.startswith("new") else "removed"
            elif line.startswith(("rename from ", "copy from ", "rename to ", "copy to ")):
                kind, direction, rest = line.split(" ", 2)
                cur["st"] = "renamed" if kind == "rename" else "copied"
                cur["prev" if direction == "from" else "new"] = _unquote_git_path(rest, False)
    push()
    return files


def _clean_raw(raw: str) -> str:
    norm = raw.strip().replace("\\", "/")
    if not norm or _BP.match(norm) or ".." in norm.split("/"):
        raise ValueError(f"disallowed: {raw!r}")
    return norm


def _is_main_ws(wid: str) -> bool:
    return wid in ("@main", "main", "")


def _not_main_ws(wid: str, op: str = "fs") -> None:
    if _is_main_ws(wid):
        raise PermissionError(f"{op} read-only @main")


def _slot_match(sid: str, wid: str | None) -> bool:
    return not wid or sid == wid or sid.endswith(f"-{wid}") or f"-{wid}-" in sid


def _is_posix_root(val: str) -> bool:
    return (
        bool(val)
        and "\\" not in val
        and not _WD.match(val)
        and not val.startswith("//")
        and (val == "~" or val.startswith(("~/", "/")))
    )


_DC_MISSING_HINT = "Add .devcontainer/devcontainer.json (or run 'init'), or pass config_source='local', inline_json, or devcontainer_files."


def _is_forbidden_dc_secret(rel_path: str) -> bool:
    base = posixpath.basename(rel_path.strip().replace("\\", "/")).lower().rstrip(".")
    return bool(base and base not in (".", "/") and (base == ".env" or base.startswith(".env.") or base.endswith((".env", ".pem", ".key"))))


def _sanitize_dc_rel_path(raw: str) -> str:
    if not isinstance(raw, str) or "\x00" in raw or not (norm := raw.strip().replace("\\", "/")):
        raise ValueError(f"bad devcontainer path: {raw!r}")
    cleaned = posixpath.normpath(norm)
    if (
        norm.startswith("/") or _WD.match(norm) or norm.endswith("/")
        or cleaned in (".", "..") or cleaned.startswith(("../", "/"))
        or any(s == ".." or s.lower() == ".git" for s in (*norm.split("/"), *cleaned.split("/")))
    ):
        raise PermissionError(f"unsafe devcontainer path: {raw!r}")
    return cleaned


def _validate_devcontainer_files(files: Any) -> dict[str, str]:
    if not isinstance(files, Mapping):
        raise ValueError("devcontainer_files must be a mapping")
    if len(files) > _MAX_DC_FILES:
        raise ValueError(f"devcontainer_files exceeds {_MAX_DC_FILES} files")
    out, seen, total = {}, set(), 0
    for k in sorted(files.keys(), key=str):
        if not isinstance(k, str) or not isinstance(files[k], str):
            raise ValueError(f"bad devcontainer_files entry: {k!r}")
        total += len(k.encode("utf-8")) + len(files[k].encode("utf-8"))
        if total > _MAX_DC_BYTES:
            raise ValueError("devcontainer_files exceeds 1 MiB")
        c = _sanitize_dc_rel_path(k)
        if _is_forbidden_dc_secret(c):
            raise ValueError(f"forbidden secret file: {c!r}")
        if (low := c.lower()) in seen:
            raise ValueError(f"duplicate devcontainer path: {c!r}")
        seen.add(low)
        out[c] = files[k]
    return out


def _scan_local_devcontainer_dir(host_dir: Path) -> dict[str, str]:
    dc = host_dir / ".devcontainer"
    if _is_path_link(dc):
        raise PermissionError(f"symlink disallowed: {dc}")
    if not dc.exists():
        return {}
    if not dc.is_dir():
        raise ValueError(f".devcontainer not a dir: {dc}")
    raw, total = {}, 0
    for dp, dns, fns in os.walk(dc, followlinks=False):
        cur, kept = Path(dp), []
        for d in sorted(dns):
            if _is_path_link(cur / d):
                raise PermissionError(f"symlink disallowed: {cur / d}")
            if d.lower() != ".git":
                kept.append(d)
        dns[:] = kept
        for fn in sorted(fns):
            fp = cur / fn
            if _is_path_link(fp) or not fp.is_file():
                raise PermissionError(f"symlink or non-file disallowed: {fp}")
            c = _sanitize_dc_rel_path(fp.relative_to(dc).as_posix())
            if _is_forbidden_dc_secret(c):
                raise ValueError(f"forbidden secret file: {c!r}")
            txt = fp.read_text(encoding="utf-8")
            total += len(c.encode("utf-8")) + len(txt.encode("utf-8"))
            if len(raw) + 1 > _MAX_DC_FILES or total > _MAX_DC_BYTES:
                raise ValueError("local .devcontainer exceeds limits")
            raw[c] = txt
    return _validate_devcontainer_files(raw)


def _format_engine_error(err_obj: Mapping[str, Any], secret: str | None = None) -> tuple[str, str]:
    code, msg = str(err_obj.get("code") or "").strip(), str(err_obj.get("message") or "").strip()
    key, hint = str(err_obj.get("key") or "").strip(), str(err_obj.get("hint") or "").strip()
    if code == "ERR_RAM_LOCKED" and "auth-unlock" not in hint:
        hint = f"Run 'devcontainer-orchestrator auth-unlock --key {key or '<key>'}'."
    elif code == "ERR_DEVCONTAINER_MISSING" and not hint:
        hint = _DC_MISSING_HINT
    head = f"{code}: {msg}" if code and msg else (code or msg or "orchestrator error")
    return code, _redact(" ".join([head, *([f"key={key}"] if key and key not in head else ()), *([f"Hint: {hint}"] if hint else ())]), secret)


def _enrich_error_text(msg: str, secret: str | None = None) -> str:
    out = _redact(msg.strip(), secret)
    if "ERR_RAM_LOCKED" in out and "auth-unlock" not in out:
        m = re.search(r'(?:key|secret)\s*[=:"\s]+([A-Za-z0-9._-]+)', out, re.I)
        return f"{out} Hint: Run 'devcontainer-orchestrator auth-unlock --key {m.group(1) if m else '<key>'}'."
    if "ERR_DEVCONTAINER_MISSING" in out and "Hint:" not in out:
        return f"{out} Hint: {_DC_MISSING_HINT}"
    return out


def _remote_quote(arg: str) -> str:
    if arg == "~":
        return '"$HOME"'
    if arg.startswith("~/"):
        return '"$HOME"/' + shlex.quote(arg[2:]) if arg[2:] else '"$HOME"/'
    return shlex.quote(arg)


def _grep_item(item: Any) -> dict[str, Any]:
    if isinstance(item, Mapping):
        return {
            "path": str(item.get("path") or ""),
            "line": int(item.get("line", 0)),
            "text": str(item.get("text") or ""),
        }
    parts = str(item).split(":", 2)
    if len(parts) == 3 and parts[1].isdigit():
        return {"path": parts[0], "line": int(parts[1]), "text": parts[2]}
    return {"path": "", "line": 0, "text": str(item)}


def _slot_branch(slot: Mapping[str, Any]) -> str:
    br = str(slot.get("branch") or "").strip()
    if br:
        return br
    branches = slot.get("branches")
    if isinstance(branches, Mapping):
        return next(
            (str(v) for v in branches.values() if isinstance(v, str) and v.strip()), ""
        )
    for repo in slot.get("repos") or ():
        if isinstance(repo, Mapping) and str(repo.get("branch") or "").strip():
            return str(repo["branch"]).strip()
    return ""


def _resolve_transport(tr_in: str | None, ssh_in: str | None) -> tuple[str, str]:
    tr = (tr_in or os.getenv("AGENT_DEVCONTAINERS_TRANSPORT") or "").strip().lower()
    ssh = (ssh_in or os.getenv("AGENT_DEVCONTAINERS_SSH_TARGET") or "").strip()
    if tr:
        if tr not in _TRANSPORTS:
            raise ValueError(f"unsupported transport: {tr_in!r}")
        if tr == "ssh":
            if not ssh:
                raise ValueError("ssh_target is required for ssh transport")
            return tr, ssh
        return tr, ("local" if tr == "local" else "")
    low = ssh.lower()
    if low == "local":
        return "local", "local"
    if low == "wsl":
        return "wsl", ""
    if low == "docker" or not ssh:
        return "docker", ""
    return "ssh", ssh


def _normalize_edit(edit: Mapping[str, Any]) -> dict[str, Any]:
    return {
        "old_string": edit["old_string"]
        if "old_string" in edit
        else edit.get("old", edit.get("target", "")),
        "new_string": edit["new_string"]
        if "new_string" in edit
        else edit.get("new", edit.get("replacement", "")),
        "replace_all": bool(edit.get("replace_all", False)),
    }


def _default_state_dir(env: Mapping[str, str]) -> Path | None:
    if env.get("state_dir"):
        return Path(env["state_dir"]).expanduser()
    if os.environ.get("PR_GATE_STATE_DIR"):
        return Path(os.environ["PR_GATE_STATE_DIR"]).expanduser()
    home = env.get("home_dir") or os.environ.get("DELIVERY_GATE_HOME")
    if home:
        return Path(home).expanduser() / "state"
    return None


def _run_proc(
    cmd: Sequence[str],
    *,
    cwd: str | None = None,
    inp: str | None = None,
    timeout: float | None = None,
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        list(cmd),
        cwd=cwd,
        input=inp,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        timeout=timeout,
        check=False,
    )


def _slot_repo(slot: Mapping[str, Any]) -> str:
    direct = str(slot.get("repo") or "").strip()
    if direct:
        return direct
    fallback_name = ""
    for repo in slot.get("repos") or ():
        if not isinstance(repo, Mapping):
            continue
        rslug = str(repo.get("repo") or "").strip()
        if rslug:
            return rslug
        rurl = str(repo.get("remote_url") or "").strip()
        if rurl:
            cleaned = rurl.rstrip("/")
            if cleaned.endswith(".git"):
                cleaned = cleaned[:-4]
            if ":" in cleaned and "://" not in cleaned:
                cleaned = cleaned.split(":", 1)[1]
            parts = [p for p in cleaned.replace("\\", "/").split("/") if p]
            if len(parts) >= 2:
                cand = f"{parts[-2]}/{parts[-1]}"
                if _OR.fullmatch(cand):
                    return cand
        if not fallback_name:
            fallback_name = str(repo.get("name") or "").strip()
    rr = str(slot.get("repo_root") or "").strip().replace("\\", "/").rstrip("/")
    if rr:
        if _OR.fullmatch(rr):
            return rr
        lo = rr.lower()
        for mk in _MK:
            if (idx := lo.rfind(mk)) >= 0:
                tail = rr[idx + len(mk) :].strip("/")
                if tail:
                    return tail
        return PurePosixPath(rr).name
    return fallback_name


def _normalize_fs_commits(raw_commits: Any) -> list[dict[str, Any]]:
    commits: list[dict[str, Any]] = []
    if not isinstance(raw_commits, Sequence) or isinstance(raw_commits, (str, bytes)):
        return commits
    for item in raw_commits:
        if not isinstance(item, Mapping):
            continue
        sha = str(item.get("sha") or item.get("SHA") or "").strip()
        if not sha:
            continue
        raw_msg = item.get("message") if "message" in item else item.get("Message")
        raw_parents = item.get("parents") if "parents" in item else item.get("Parents")
        parents = (
            [str(p).strip() for p in raw_parents if str(p).strip()]
            if isinstance(raw_parents, Sequence) and not isinstance(raw_parents, (str, bytes))
            else []
        )
        commits.append({
            "sha": sha,
            "message": str(raw_msg or "").rstrip("\r\n"),
            "parents": parents,
        })
    return commits


def _lease_dict(
    workspace_id: str,
    project_root: PurePath,
    holder: str,
    session_sha256: str = "",
    branch: str = "",
    state: str = "active",
    repo: str = "",
) -> dict[str, Any]:
    return {
        "workspace_id": workspace_id,
        "project_root": str(project_root),
        "holder": holder,
        "session_sha256": session_sha256,
        "branch": branch,
        "state": state,
        "worktree_path": None,
        "repo": repo,
    }


def _guard_decision(
    action: str,
    reason: str,
    *,
    rewritten_command: str | None = None,
    rewritten_args: Mapping[str, Any] | None = None,
) -> dict[str, Any]:
    return {
        "action": action,
        "reason": reason,
        "rewritten_command": rewritten_command,
        "rewritten_args": dict(rewritten_args) if rewritten_args else None,
    }


def _has_lt(val: Any) -> bool:
    if isinstance(val, Mapping):
        return any(
            str(k).strip().lower() == "lease_token" or _has_lt(v)
            for k, v in val.items()
        )
    if isinstance(val, Sequence) and not isinstance(val, (str, bytes)):
        return any(_has_lt(item) for item in val)
    return False


def _norm_tool_name(raw: Any) -> str:
    c = str(raw or "").strip().rsplit(":", 1)[-1].rsplit("__", 1)[-1]
    if not c.startswith("mcp_"):
        return c
    known = (
        "slot_acquire", "slot_release", "slot_status", "slot_resume",
        "slot_write", "slot_edit", "slot_exec", "slot_read",
        "slot_grep", "slot_glob", "slot_diff", "slot_park", "slot_put",
        "acquire", "release", "status", "resume",
        "write", "edit", "exec", "read",
        "grep", "glob", "diff", "park", "put",
    )
    for s in known:
        if c.endswith("_" + s):
            return s
    parts = c.split("_", 2)
    return parts[2] if len(parts) == 3 and parts[2] else c


def _git_subcmd(tokens: Sequence[str]) -> str:
    i = 1
    while i < len(tokens):
        tok = str(tokens[i])
        if tok in ("-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--exec-path") and i + 1 < len(tokens):
            i += 2
        elif tok.startswith("-C") and len(tok) > 2:
            i += 1
        elif tok.startswith("-"):
            i += 1
        else:
            return tok.lower()
    return ""


def _split_shell_segs(tokens: Sequence[str]) -> list[list[str]]:
    segs: list[list[str]] = []
    cur: list[str] = []
    for tok in tokens:
        if tok in _SHELL_OPS:
            if cur:
                segs.append(cur)
                cur = []
        else:
            cur.append(tok)
    if cur:
        segs.append(cur)
    return segs


def _split_cmd_str(text: str) -> list[str]:
    text = re.sub(r"(\&\&|\|\||;|\|)", r" \1 ", text)
    try:
        return shlex.split(text)
    except ValueError:
        return text.split()


def _unwrap_seg(toks: Sequence[str]) -> tuple[list[str], list[list[str]] | None]:
    cur = list(toks)
    for _ in range(8):
        if not cur:
            return [], None
        exe = cur[0].replace("\\", "/").rsplit("/", 1)[-1].lower()
        if exe == "env":
            i = 1
            while i < len(cur) and (cur[i].startswith("-") or ("=" in cur[i] and not cur[i].startswith("="))):
                if cur[i] in ("-u", "--unset", "-C", "--chdir"):
                    i += 2
                elif cur[i] in ("-S", "--split-string") and i + 1 < len(cur):
                    cur = _split_cmd_str(cur[i + 1]) + cur[i + 2 :]
                    break
                else:
                    i += 1
            else:
                cur = cur[i:]
            continue
        if exe in _SHELL_BINS:
            i = 1
            while i < len(cur) and cur[i] != "--":
                if cur[i] in ("-o", "+o"):
                    i += 2
                elif cur[i].startswith("-") and not cur[i].startswith("--") and "c" in cur[i][1:] and i + 1 < len(cur):
                    return [], _split_shell_segs(_split_cmd_str(cur[i + 1]))
                elif len(cur[i]) > 1 and cur[i][0] in "-+":
                    i += 1
                else:
                    break
            if i < len(cur) and cur[i] == "--":
                i += 1
            cur = cur[i:]
            continue
        break
    return cur, None


def _is_seg_mutating(toks: Sequence[str]) -> bool:
    cur, inner = _unwrap_seg(toks)
    if inner is not None:
        return any(_is_seg_mutating(seg) for seg in inner)
    if not cur:
        return False
    if any(t in _REDIR_OPS or (not _FD_DUP_RE.match(t) and _REDIR_PREFIX_RE.match(t)) for t in cur):
        return True
    cmd = cur[0].replace("\\", "/").rsplit("/", 1)[-1].lower().removesuffix(".exe")
    if cmd in _MUTATING_CMDS:
        return True
    if cmd in ("sed", "perl", "awk") and any(a.startswith("-i") for a in cur[1:]):
        return True
    if cmd == "git":
        return _git_subcmd(cur) in _MUTATING_GIT
    if _PY_BIN_RE.match(cmd) and "-c" in cur[1:]:
        joined = " ".join(cur)
        return any(k in joined for k in ("write", "open(", "unlink", "rmdir", "mkdir", "replace(", "rename(", "rmtree", "chmod"))
    return cmd in ("node", "ruby", "perl") and any(f in cur[1:] for f in ("-e", "-p"))


def _is_slot_exec_mutating(tokens: Sequence[str], args: Any) -> bool:
    if tokens and any(_is_seg_mutating(seg) for seg in _split_shell_segs(tokens)):
        return True
    if isinstance(args, Mapping):
        for k in _CMD_ARG_KEYS:
            val = args.get(k)
            if isinstance(val, str) and val.strip():
                if any(_is_seg_mutating(seg) for seg in _split_shell_segs(_split_cmd_str(val))):
                    return True
            elif isinstance(val, Sequence) and not isinstance(val, (str, bytes)):
                if any(_is_seg_mutating(seg) for seg in _split_shell_segs([str(x) for x in val])):
                    return True
    return False


def _extract_strings(tokens: Sequence[str], args: Any, *, paths_only: bool = False) -> list[str]:
    out = [] if paths_only else [str(t) for t in tokens if isinstance(t, str)]
    if isinstance(args, Mapping):
        keys = _PATH_KEYS if paths_only else (*_PATH_KEYS, *_CMD_ARG_KEYS)
        for k in keys:
            val = args.get(k)
            if isinstance(val, str) and val.strip():
                out.append(val)
            elif isinstance(val, Sequence) and not isinstance(val, (str, bytes)):
                out.extend(str(x) for x in val if isinstance(x, str) and x.strip())
        if isinstance(raw_paths := args.get("paths"), Sequence) and not isinstance(raw_paths, (str, bytes)):
            out.extend(p for p in raw_paths if isinstance(p, str) and p.strip())
    elif not paths_only and isinstance(args, Sequence) and not isinstance(args, (str, bytes)):
        out.extend(item for item in args if isinstance(item, str) and item.strip())
    return out


def _is_protected_path(lo: str, td: str) -> bool:
    base = lo.rsplit("/", 1)[-1]
    return bool(
        (td and (lo == td or lo.startswith(td + "/") or td in lo))
        or any(k in lo for k in _PROTECTED_PATH_TOKENS)
        or lo == "orchestrator.sock" or lo.endswith("/orchestrator.sock")
        or lo == ".devcontainer/agent-devcontainer/agent.env"
        or (lo.endswith("/agent.env") and ".devcontainer/agent-devcontainer" in lo)
        or lo.endswith(("/state/leases", "/state/signing", "/state/auth", "/agent-devcontainers-tokens"))
        or (base.startswith("container_signing.") and base.endswith((".key", ".pem")))
    )


def _is_test_seg(toks: Sequence[str]) -> bool:
    cur, inner = _unwrap_seg(toks)
    if inner is not None:
        return bool(inner) and all(_is_test_seg(seg) for seg in inner)
    if not cur or any(t in _REDIR_OPS or (not _FD_DUP_RE.match(t) and _REDIR_PREFIX_RE.match(t)) for t in cur):
        return False
    cmd = cur[0].replace("\\", "/").rsplit("/", 1)[-1].lower().removesuffix(".exe")
    if cmd in ("pytest", "py.test"):
        return True
    i = 1
    while _PY_BIN_RE.match(cmd) and i < len(cur):
        if cur[i] in ("-W", "-X"):
            i += 2
        elif cur[i] == "-m" and i + 1 < len(cur):
            return cur[i + 1] in ("unittest", "pytest")
        elif cur[i].startswith("-"):
            i += 1
        else:
            break
    return False


def _is_test_cmd(tokens: Sequence[str], args: Any) -> bool:
    segs: list[list[str]] = _split_shell_segs(tokens) if tokens else []
    if not segs and isinstance(args, Mapping):
        for k in _CMD_ARG_KEYS:
            val = args.get(k)
            if isinstance(val, str) and val.strip():
                segs = _split_shell_segs(_split_cmd_str(val))
                break
            if isinstance(val, Sequence) and not isinstance(val, (str, bytes)) and val:
                segs = _split_shell_segs([str(x) for x in val])
                break
    return bool(segs) and all(_is_test_seg(seg) for seg in segs)


class AgentDevcontainersOrchestratorApp(StdioApp):
    name = "agent-devcontainers-orchestrator"
    version = "0.3.0"
    provides = ("workspace", "guard")

    def __init__(self, *, runner: Callable[..., Any] | None = None) -> None:
        super().__init__()
        self._runner = runner
        self._lease_tokens: dict[str, str] = {}
        self._use_wsl_fallback = False
        self.transport = "docker"
        self.ssh_target = ""
        self.engine_container = _DE
        self.engine_bin = _DE
        self.projects_root: PurePath = PurePosixPath("/projects")
        self._state_dir: Path | None = None
        self._tokens_dir: Path | None = None
        self._repo = ""
        self._configured_root = ""

        self.register("workspace.resolve_project_root", self.resolve_project_root)
        self.register("workspace.writable_roots", self.writable_roots)
        self.register("workspace.project_clone", self.project_clone)
        self.register("workspace.acquire", self.acquire)
        self.register("workspace.resume", self.resume)
        self.register("workspace.status", self.status)
        self.register("workspace.verify_session_lease", self.verify_session_lease)
        self.register("workspace.exec", self.exec_cmd)
        self.register("workspace.fs_read", self.fs_read)
        self.register("workspace.fs_grep", self.fs_grep)
        self.register("workspace.fs_glob", self.fs_glob)
        self.register("workspace.fs_diff", self.fs_diff)
        self.register("workspace.fs_write", self.fs_write)
        self.register("workspace.fs_edit", self.fs_edit)
        self.register("workspace.commit_log", self.commit_log)
        self.register("workspace.compare_commits", self.compare_commits)
        self.register("workspace.fetch", self.fetch)
        self.register("workspace.checkout", self.checkout)
        self.register("workspace.is_ancestor", self.is_ancestor)
        self.register("workspace.rebase", self.rebase)
        self.register("workspace.push", self.push)
        self.register("workspace.park", self.park)
        self.register("workspace.release", self.release)
        self.register("guard.eval", self.guard_eval)

        self._configure({}, {})

    def _configure(
        self, opts: Mapping[str, Any], env: Mapping[str, str]
    ) -> None:
        for key in (
            "transport",
            "ssh_target",
            "engine_container",
            "engine_bin",
        ):
            if opts.get(key) is not None and not isinstance(opts.get(key), str):
                raise ValueError(f"bad {key}: {opts.get(key)!r}")
        self.transport, self.ssh_target = _resolve_transport(
            opts.get("transport"), opts.get("ssh_target")
        )
        self._use_wsl_fallback = False
        ec = (
            opts.get("engine_container")
            or os.getenv("DEVCONTAINER_ORCHESTRATOR_CONTAINER")
            or _DE
        ).strip()
        if not _CN.fullmatch(ec):
            raise ValueError(f"bad engine_container: {ec!r}")
        eb = str(opts.get("engine_bin") or _DE).strip()
        if not eb or any(c.isspace() or c == "\x00" for c in eb):
            raise ValueError(f"bad engine_bin: {eb!r}")
        if self.transport == "ssh" and (
            not self.ssh_target
            or self.ssh_target.startswith("-")
            or any(c.isspace() or c == "\x00" for c in self.ssh_target)
        ):
            raise ValueError(f"bad ssh_target: {self.ssh_target!r}")
        self.engine_container = ec
        self.engine_bin = eb
        raw_pr = str(opts.get("projects_root") or "").strip()
        if not raw_pr:
            if self.transport == "local":
                raw_pr = str(env.get("projects_root") or "~/Projects")
            else:
                ov = str(env.get("projects_root_override") or "").strip()
                raw_pr = ov if _is_posix_root(ov) else "/projects"
        if self.transport == "local":
            self.projects_root = Path(raw_pr).expanduser()
        else:
            norm = raw_pr.replace("\\", "/")
            self.projects_root = PurePosixPath(
                "/projects"
                if (not norm or _WD.match(norm) or norm.startswith("//"))
                else norm
            )
        self._state_dir = _default_state_dir(env)
        self._tokens_dir = (
            self._state_dir / "agent-devcontainers-tokens"
            if self._state_dir is not None
            else None
        )

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        self._repo = str(self.config.get("repo") or "")
        self._configured_root = str(self.config.get("project_root") or "")
        opts = self.config.get("options")
        opts_map = opts if isinstance(opts, Mapping) else {}
        self._configure(opts_map, self.env)

    def _resolve_root(self, raw_path: str) -> PurePath:
        if "\x00" in raw_path:
            raise ValueError(f"disallowed: {raw_path!r}")
        n = _clean_raw(raw_path)
        lo, b = n.lower().rstrip("/"), _norm_lower(self.projects_root)
        remote = self.transport != "local"
        slug = self._repo if (remote and _OR.fullmatch(self._repo)) else ""
        rname = slug.split("/", 1)[1].lower() if slug else ""
        cfg_n = _norm_lower(self._configured_root) if self._configured_root else ""
        pick = lambda t: PurePosixPath(t) if (remote and _OR.fullmatch(t)) else (PurePosixPath(slug) if (slug and t.lower() == rname) else self.projects_root / t)

        if _OR.fullmatch(n):
            return Path(n) if not remote else PurePosixPath(n)
        if slug and (n == "." or (cfg_n and lo == cfg_n) or lo == rname or lo.endswith("/" + slug.lower())):
            return PurePosixPath(slug)
        if lo == b:
            return self.projects_root
        if lo.startswith(b + "/"):
            return pick(n[len(b) + 1 :].strip("/"))
        best = max(((idx, len(mk)) for mk in _MK if (idx := lo.rfind(mk)) >= 0), default=(-1, 0))
        if best[0] >= 0 and (tail := n[best[0] + best[1] :].strip("/")):
            return pick(tail)
        if not remote:
            return self.projects_root / n.strip("/") if (not n.startswith(("/", "~")) and not _WD.match(n)) else Path(n).expanduser()
        if _WD.match(n):
            if not (tail := n.split(":", 1)[1].strip("/")):
                raise ValueError(f"disallowed: {raw_path!r}")
            name = PurePosixPath(tail).name
            return PurePosixPath(slug) if (slug and name.lower() == rname) else self.projects_root / name
        if n.startswith(("/", "~")):
            return PurePosixPath(slug) if (slug and PurePosixPath(n).name.lower() == rname) else PurePosixPath(n)
        return self.projects_root / n.strip("/")

    def _parg(self, p: Path | str) -> str:
        root = self._resolve_root(str(p))
        if isinstance(root, PurePosixPath) or (isinstance(root, Path) and not root.is_absolute()):
            return root.as_posix()
        return str(root)

    def _token_file(self, wid: str) -> Path | None:
        if self._tokens_dir is None:
            return None
        slug = _SAFE_TOK.sub("__", wid.strip()).replace("..", "_").strip("._")
        if not slug:
            raise ValueError(f"bad workspace_id: {wid!r}")
        return self._tokens_dir / f"{slug}.token"

    def _save_token(self, wid: str, tok: str) -> None:
        if not tok:
            return
        self._lease_tokens[wid] = tok
        tf = self._token_file(wid)
        if tf is None:
            return
        assert self._tokens_dir is not None and self._state_dir is not None
        if _is_path_link(self._state_dir) or _is_path_link(self._tokens_dir) or _is_path_link(tf):
            raise PermissionError(f"symlink disallowed: {tf}")
        self._tokens_dir.mkdir(parents=True, exist_ok=True)
        try:
            os.chmod(self._tokens_dir, 0o700)
        except OSError:
            pass
        tmp = self._tokens_dir / f".tok-{os.getpid()}-{secrets.token_hex(6)}"
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as fh:
                if (fchmod := getattr(os, "fchmod", None)) is not None:
                    fchmod(fh.fileno(), 0o600)
                fh.write(tok + "\n")
                fh.flush()
            os.replace(tmp, tf)
        except BaseException:
            if tmp.exists():
                tmp.unlink()
            raise

    def _load_token(self, wid: str) -> str:
        if tok := self._lease_tokens.get(wid):
            return tok
        tf = self._token_file(wid)
        if tf is not None and not _is_path_link(tf) and tf.is_file():
            tok = tf.read_text(encoding="utf-8").strip()
            if tok:
                self._lease_tokens[wid] = tok
                return tok
        return ""

    def _drop_token(self, wid: str) -> None:
        self._lease_tokens.pop(wid, None)
        tf = self._token_file(wid)
        if tf is not None and not _is_path_link(tf) and tf.is_file():
            tf.unlink()

    def _ex(
        self,
        dev_args: Sequence[Any],
        *,
        stdin: str | None = None,
        timeout: float | None = None,
        secret: str | None = None,
    ) -> Any:
        arg_s = lambda a: (
            a.as_posix()
            if isinstance(a, PurePosixPath) or (isinstance(a, Path) and not a.is_absolute())
            else str(a)
        )
        dargs = [arg_s(a) for a in dev_args]
        if self.transport == "local":
            cmd = [self.engine_bin, *dargs]
        elif self.transport == "docker":
            if self._use_wsl_fallback:
                cmd = ["wsl.exe", "-e", "docker", "exec", "-i", self.engine_container, self.engine_bin, *dargs]
            else:
                cmd = ["docker", "exec", "-i", self.engine_container, self.engine_bin, *dargs]
        elif self.transport == "wsl":
            cmd = ["wsl.exe", "-e", "docker", "exec", "-i", self.engine_container, self.engine_bin, *dargs]
        else:
            quoted = " ".join(
                _remote_quote(arg_s(a)) if isinstance(a, PurePath) else shlex.quote(str(a))
                for a in (self.engine_bin, *dev_args)
            )
            cmd = [
                "ssh",
                "-T",
                "-o",
                "BatchMode=yes",
                self.ssh_target,
                f"docker exec -i {shlex.quote(self.engine_container)} {quoted}",
            ]
        wsl_fb = (
            lambda: self.transport == "docker"
            and not self._use_wsl_fallback
            and self._runner is None
            and os.name == "nt"
            and bool(shutil.which("wsl.exe"))
        )
        try:
            if self._runner is not None:
                return self._runner(
                    cmd,
                    cwd=None,
                    input=stdin,
                    capture_output=True,
                    text=True,
                    timeout=timeout,
                    check=False,
                )
            try:
                res = _run_proc(cmd, inp=stdin, timeout=timeout)
            except FileNotFoundError:
                if not wsl_fb():
                    raise
                res = _run_proc(["wsl.exe", "-e", *cmd], inp=stdin, timeout=timeout)
                self._use_wsl_fallback = True
                return res
            if (
                getattr(res, "returncode", 0) != 0
                and any(k in (getattr(res, "stderr", "") or "").lower() for k in _WSL_ERR)
                and wsl_fb()
            ):
                res = _run_proc(["wsl.exe", "-e", *cmd], inp=stdin, timeout=timeout)
                self._use_wsl_fallback = True
                return res
            return res
        except Exception as err:
            raise RuntimeError(_redact(str(err), secret)) from err

    @staticmethod
    def _raise_err(code: str, msg: str) -> None:
        if code in ("ERR_READONLY_REPO", "ERR_PATH_ESCAPE") or "ERR_READONLY_REPO" in msg or "ERR_PATH_ESCAPE" in msg:
            raise PermissionError(msg)
        raise RuntimeError(msg)

    def _run_json_cmd(self, args: Sequence[Any], *, stdin: str | None = None, timeout: float | None = None, secret: str | None = None, label: str = "command") -> dict[str, Any]:
        proc = self._ex(args, stdin=stdin, timeout=timeout, secret=secret)
        raw = (proc.stdout or "").strip()
        data: dict[str, Any] = {}
        if raw.startswith("{"):
            try:
                parsed = json.loads(raw)
                if isinstance(parsed, dict):
                    data = parsed
            except ValueError:
                pass
        if proc.returncode or data.get("ok") is False:
            err_val = data.get("error")
            if isinstance(err_val, Mapping):
                code, msg = _format_engine_error(err_val, secret=secret)
                self._raise_err(code, msg)
            self._raise_err("", _enrich_error_text(str(err_val or proc.stderr or raw or f"{label} failed"), secret=secret))
        return data

    def _op(self, args: Sequence[Any], *, stdin: str | None = None, timeout: float | None = None, secret: str | None = None) -> dict[str, Any]:
        return self._run_json_cmd(["operator", *args], stdin=stdin, timeout=timeout, secret=secret, label=f"operator {args[0]}")

    def _ipc(self, method: str, payload: Mapping[str, Any], *, timeout: float | None = None, secret: str | None = None) -> dict[str, Any]:
        req = {"method": method, "request_id": f"dg-{secrets.token_hex(6)}", "payload": dict(payload)}
        data = self._run_json_cmd(["ipc"], stdin=json.dumps(req) + "\n", timeout=timeout, secret=secret, label=f"ipc {method}")
        return dict(data["payload"]) if isinstance(data.get("payload"), Mapping) else data

    def resolve_project_root(self, params: dict[str, Any]) -> dict[str, Any]:
        return {"project_root": str(self._resolve_root(str(params.get("raw_path") or "")))}

    def writable_roots(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"writable_roots": []}

    def project_clone(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or params.get("project") or params.get("project_root") or self._repo or "").strip()
        if not repo or repo.startswith("-") or any(c.isspace() or c == "\x00" for c in repo):
            raise ValueError(f"invalid repo for project_clone: {repo!r}")
        return self._run_json_cmd(["project", "clone", repo, "--json"], timeout=params.get("timeout"), label="project clone")

    def _find_local_host_dir(self, raw_pr: str) -> Path | None:
        cands = ([raw_pr] if raw_pr else []) + ([self._configured_root] if self._configured_root and raw_pr in ("", ".", self._repo) else [])
        for cand in cands:
            if ".." not in cand and "\x00" not in cand:
                p = Path(cand).expanduser()
                if p.is_dir() and ((p / ".devcontainer").exists() or _is_path_link(p / ".devcontainer")):
                    return p
        return None

    def acquire(self, params: dict[str, Any]) -> dict[str, Any]:
        holder, sid_in = str(params["holder"]), params.get("session_id")
        opts = dict(params["options"]) if isinstance(params.get("options"), Mapping) else {}
        for k in ("slot_id slot ephemeral wait fresh_db refresh timeout allow_hosts cmd_timeout inline_json config_source devcontainer_files project_remote_hint remote_hint".split()):
            if k in params and k not in opts:
                opts[k] = params[k]

        raw_cs = opts.get("config_source")
        if raw_cs is not None and (not isinstance(raw_cs, str) or (raw_cs.strip().lower() not in ("", *_CONFIG_SOURCES))):
            raise ValueError(f"invalid config_source: {raw_cs!r}")
        cs = raw_cs.strip().lower() if isinstance(raw_cs, str) else ""

        raw_ij = opts.get("inline_json")
        if raw_ij is not None and not isinstance(raw_ij, (str, Mapping)):
            raise ValueError("inline_json must be a string or mapping")
        ij = json.dumps(dict(raw_ij)) if isinstance(raw_ij, Mapping) else (raw_ij or "")

        raw_pr = str(params.get("project_root") or "").strip()
        root: PurePath | None = None if (not raw_pr and ij.strip()) else self._resolve_root(raw_pr)
        if opts.get("devcontainer_files") is not None:
            dc_files = _validate_devcontainer_files(opts["devcontainer_files"])
        elif not ij.strip() and cs != "remote":
            dc_files = _scan_local_devcontainer_dir(h) if (h := self._find_local_host_dir(raw_pr)) is not None else {}
        else:
            dc_files = {}

        rh = opts.get("project_remote_hint") or opts.get("remote_hint")
        slot = opts.get("slot_id") or opts.get("slot")
        hosts = [str(h) for h in (opts.get("allow_hosts") or ())]
        if dc_files:
            pl: dict[str, Any] = {"holder": holder, "devcontainer_files": dc_files}
            if root is not None:
                pl["project"] = root.as_posix() if isinstance(root, PurePosixPath) or not root.is_absolute() else str(root)
            for k, v in (("session_id", sid_in), ("slot_id", slot), ("inline_json", ij), ("config_source", cs), ("project_remote_hint", rh)):
                if v:
                    pl[k] = str(v)
            for opt in ("ephemeral", "wait", "fresh_db", "refresh"):
                if opts.get(opt):
                    pl[opt] = True
            if opts.get("timeout") is not None:
                pl["timeout_sec"] = int(opts["timeout"])
            if hosts:
                pl["allow_hosts"] = hosts
            d = self._ipc("acquire", pl, timeout=opts.get("cmd_timeout"))
        else:
            args: list[Any] = ["acquire", *(["--project", root] if root is not None else ()), "--holder", holder, *(["--session", str(sid_in)] if sid_in else ())]
            for flag, v in (("--slot", slot), ("--timeout", opts.get("timeout")), ("--inline-json", ij), ("--config-source", cs), ("--remote-hint", rh)):
                if v not in (None, ""):
                    args += [flag, str(v)]
            for opt in ("ephemeral", "wait", "fresh_db", "refresh"):
                if opts.get(opt):
                    args.append(f"--{opt.replace('_', '-')}")
            for h in hosts:
                args += ["--allow-host", h]
            d = self._op([*args, "--json"], timeout=opts.get("cmd_timeout"))

        sid = str(d.get("slot_id") or d.get("slot") or d.get("id") or "").strip()
        if not sid:
            raise RuntimeError("operator acquire returned no slot_id")
        if tok := str(d.pop("lease_token", "") or "").strip():
            self._save_token(sid, tok)
        return {
            **_lease_dict(sid, root if root is not None else PurePosixPath("."), str(d.get("holder") or holder), _sha256_str(str(sid_in or "")), _slot_branch(d), _STATE_MAP.get(str(d.get("state") or "active").lower(), "active")),
            "devcontainer_source": str(d.get("devcontainer_source") or ""),
            "devcontainer_sha256": str(d.get("devcontainer_sha256") or ""),
            "differs_from_remote": d.get("differs_from_remote") if "differs_from_remote" in d else None,
        }

    def resume(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        wid = str(params["workspace_id"])
        holder = str(params["holder"])
        session_id = params.get("session_id")
        d = self._op([
            "resume",
            wid,
            "--project",
            root,
            "--holder",
            holder,
            *(["--session", str(session_id)] if session_id else ()),
            "--json",
        ])
        sid = str(d.get("slot_id") or wid).strip()
        if tok := str(d.pop("lease_token", "") or "").strip():
            self._save_token(sid, tok)
        return _lease_dict(
            sid,
            root,
            str(d.get("holder") or holder),
            _sha256_str(str(session_id or "")) or str(d.get("session_sha256") or ""),
            _slot_branch(d),
            _STATE_MAP.get(str(d.get("state") or "active").lower(), "active"),
        )

    def status(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        target_wid = params.get("workspace_id")
        mkp = Path if self.transport == "local" else PurePosixPath

        def _collect(data: Mapping[str, Any]) -> list[dict[str, Any]]:
            out: list[dict[str, Any]] = []
            for s in data.get("slots") or ():
                if not isinstance(s, Mapping):
                    continue
                sid = str(s.get("slot_id") or s.get("slot") or s.get("id") or "").strip()
                if not sid or not _slot_match(sid, target_wid):
                    continue
                rr = str(s.get("repo_root") or "").strip()
                out.append(
                    _lease_dict(
                        sid,
                        mkp(rr) if rr else root,
                        str(s.get("holder") or ""),
                        str(s.get("session_sha256") or ""),
                        _slot_branch(s),
                        _STATE_MAP.get(str(s.get("state") or "active").lower(), "active"),
                        repo=_slot_repo(s),
                    )
                )
            return out

        d = self._op(["status", "--project", root, "--json"])
        leases = _collect(d)
        if not leases and target_wid:
            leases = _collect(self._op(["status", "--json"]))
        return {"leases": leases}

    def verify_session_lease(self, params: dict[str, Any]) -> dict[str, Any]:
        session_id = str(params.get("session_id") or "")
        head_ref = str(params.get("head_ref") or "")
        if not session_id.strip():
            return {"valid": False}
        root = self._resolve_root(str(params["project_root"]))
        proc = self._ex(["operator", "status", "--project", root, "--json"])
        if proc.returncode:
            return {"valid": False}
        try:
            slots = json.loads(proc.stdout or "{}").get("slots") or ()
        except ValueError:
            return {"valid": False}
        want = _sha256_str(session_id)
        tags = (f"[{session_id}]", f"[local_{session_id}]")
        for s in slots:
            if not isinstance(s, Mapping) or str(s.get("state") or "active").lower() != "active":
                continue
            if head_ref:
                sbr = str(s.get("branch") or "")
                sbrs = s.get("branches")
                vals = (
                    list(sbrs.values())
                    if isinstance(sbrs, Mapping)
                    else (list(sbrs) if isinstance(sbrs, (list, tuple)) else [])
                )
                if (sbr and sbr != head_ref and head_ref not in vals) or (
                    not sbr and vals and head_ref not in vals
                ):
                    continue
            if ssha := str(s.get("session_sha256") or "").strip().lower():
                if ssha == want:
                    return {"valid": True}
                continue
            if any(t in f"{s.get('holder', '')} {s.get('owner', '')}" for t in tags):
                return {"valid": True}
            if sid := str(s.get("slot_id") or s.get("slot") or "").strip():
                chk = self._ex(
                    ["operator", "lease-check", sid, "--project", root, "--session", session_id, "--json"]
                )
                if chk.returncode == 0:
                    raw = (chk.stdout or "").strip()
                    if not raw.startswith("{"):
                        return {"valid": True}
                    try:
                        if bool(json.loads(raw).get("valid")):
                            return {"valid": True}
                    except ValueError:
                        pass
        return {"valid": False}

    def exec_cmd(self, params: dict[str, Any]) -> dict[str, Any]:
        self._resolve_root(str(params["project_root"]))
        wid = str(params["workspace_id"])
        tok = self._load_token(wid)
        if not tok:
            raise RuntimeError(f"missing lease token for workspace {wid!r}")
        raw_cmd = params["command"]
        if not isinstance(raw_cmd, Sequence) or isinstance(raw_cmd, (str, bytes)) or not raw_cmd:
            raise ValueError("command must be a non-empty list")
        cwd = params.get("cwd")
        timeout = params.get("timeout")
        args: list[Any] = [
            "operator",
            "exec",
            wid,
            "--lease-token",
            tok,
            *(["--cwd", str(cwd)] if cwd else ()),
            *(["--timeout", str(int(timeout))] if timeout is not None else ()),
            "--json",
            "--",
            *[str(c) for c in raw_cmd],
        ]
        proc = self._ex(args, timeout=timeout, secret=tok)
        raw = (proc.stdout or "").strip()
        if raw.startswith("{"):
            try:
                d = json.loads(raw)
                if isinstance(d, Mapping) and "exit_code" in d:
                    return {
                        "exit_code": int(d["exit_code"]),
                        "stdout": str(d.get("stdout") or "").replace(tok, "[REDACTED]"),
                        "stderr": _redact(str(d.get("stderr") or ""), tok),
                    }
            except ValueError:
                pass
        if proc.returncode:
            raise RuntimeError(_redact((proc.stderr or raw or f"exec {wid} failed").strip(), tok))
        return {
            "exit_code": 0,
            "stdout": (proc.stdout or "").replace(tok, "[REDACTED]"),
            "stderr": _redact(proc.stderr or "", tok),
        }

    def _fs(
        self,
        project_root: str,
        op: str,
        wid: str,
        payload: Mapping[str, Any],
        *,
        mut: bool = False,
    ) -> dict[str, Any]:
        root = self._resolve_root(project_root)
        parg = self._parg(project_root)
        sl = "@main" if _is_main_ws(wid) else wid
        if mut:
            _not_main_ws(sl, op)
        body = {
            **{k: v for k, v in payload.items() if k != "lease_token"},
            "op": op,
            "target": sl,
            "project": parg,
        }
        d = self._op(["fs", op, sl, "--project", root, "--stdin-json"], stdin=json.dumps(body))
        d.pop("lease_token", None)
        return d

    def fs_read(self, params: dict[str, Any]) -> dict[str, Any]:
        rel = str(params["path"])
        offset_line = max(1, int(params.get("offset_line") or 1))
        limit_lines = int(params.get("limit_lines") or 400)
        end = offset_line + limit_lines - 1 if limit_lines > 0 else 0
        d = self._fs(
            str(params["project_root"]),
            "read",
            str(params.get("workspace_id") or ""),
            {"path": rel, "start_line": offset_line, **({"end_line": end} if end > 0 else {})},
        )
        content = str(d.get("content") or "")
        return {
            "ok": True,
            "path": d.get("path") or rel,
            "content": content,
            "sha256": str(d.get("sha256") or ""),
            "total_lines": int(d["total_lines"])
            if d.get("total_lines") is not None
            else len(content.splitlines()),
        }

    def fs_grep(self, params: dict[str, Any]) -> dict[str, Any]:
        rel = params.get("path")
        d = self._fs(
            str(params["project_root"]),
            "grep",
            str(params.get("workspace_id") or ""),
            {"pattern": str(params["pattern"]), **({"path": str(rel)} if rel else {})},
        )
        return {
            "ok": True,
            "matches": [_grep_item(m) for m in (d.get("matches") or ())],
            "truncated": bool(d.get("truncated")),
        }

    def fs_glob(self, params: dict[str, Any]) -> dict[str, Any]:
        d = self._fs(
            str(params["project_root"]),
            "glob",
            str(params.get("workspace_id") or ""),
            {"pattern": str(params["pattern"])},
        )
        raw = d.get("paths") if "paths" in d else d.get("matches")
        return {
            "ok": True,
            "paths": [str(x) for x in (raw or ())],
            "truncated": bool(d.get("truncated")),
        }

    def fs_diff(self, params: dict[str, Any]) -> dict[str, Any]:
        base_ref = params.get("base_ref")
        d = self._fs(
            str(params["project_root"]),
            "diff",
            str(params.get("workspace_id") or ""),
            {"base_ref": str(base_ref)} if base_ref else {},
        )
        return {"ok": True, "diff": str(d.get("diff") or ""), "truncated": bool(d.get("truncated"))}

    def fs_write(self, params: dict[str, Any]) -> dict[str, Any]:
        rel = str(params["path"])
        content = str(params["content"])
        exp = params.get("expected_sha256")
        d = self._fs(
            str(params["project_root"]),
            "write",
            str(params["workspace_id"]),
            {"path": rel, "content": content, **({"expected_sha256": str(exp)} if exp else {})},
            mut=True,
        )
        nbytes = (
            d["bytes"]
            if d.get("bytes") is not None
            else (d["size_bytes"] if d.get("size_bytes") is not None else len(content.encode("utf-8")))
        )
        return {
            "ok": True,
            "path": d.get("path") or rel,
            "sha256": str(d.get("sha256") or ""),
            "bytes": int(nbytes),
        }

    def fs_edit(self, params: dict[str, Any]) -> dict[str, Any]:
        wid = str(params["workspace_id"])
        _not_main_ws(wid, "edit")
        edits = params.get("edits")
        if not isinstance(edits, Sequence) or not edits:
            raise ValueError("empty edits")
        rel = str(params["path"])
        sha = str(params.get("expected_sha256") or "")
        if not sha:
            sha = str(
                self.fs_read({
                    "project_root": params["project_root"],
                    "workspace_id": wid,
                    "path": rel,
                    "offset_line": 1,
                    "limit_lines": 1,
                }).get("sha256")
                or ""
            )
        total = 0
        for item in edits:
            ne = _normalize_edit(item)
            d = self._fs(
                str(params["project_root"]),
                "edit",
                wid,
                {
                    "path": rel,
                    "old_text": ne["old_string"],
                    "new_text": ne["new_string"],
                    "replace_all": ne["replace_all"],
                    **({"expected_sha256": sha} if sha else {}),
                },
                mut=True,
            )
            total += int(d["replacements"]) if d.get("replacements") is not None else 1
            sha = str(d.get("sha256") or "")
        return {"ok": True, "path": rel, "sha256": sha, "replacements": total}

    def _git_exec(
        self,
        params: Mapping[str, Any],
        git_args: Sequence[str],
        *,
        check: bool = True,
        mut: bool = False,
        op: str = "git",
    ) -> dict[str, Any]:
        wid = str(params.get("workspace_id") or "")
        if mut:
            _not_main_ws(wid, op)
        res = self.exec_cmd({
            "project_root": params["project_root"],
            "workspace_id": wid,
            "command": ["git", *git_args],
        })
        if check and int(res["exit_code"]) != 0:
            msg = str(res.get("stderr") or res.get("stdout") or f"git {git_args[0]} failed").strip()
            raise RuntimeError(msg)
        return res

    def commit_log(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_base = params.get("base_ref")
        base_ref = _validate_git_arg(raw_base, "base_ref") if raw_base is not None else None
        payload: dict[str, Any] = {"base_ref": base_ref} if base_ref is not None else {}
        try:
            d = self._fs(
                str(params["project_root"]),
                "log",
                str(params.get("workspace_id") or ""),
                payload,
            )
            return {"commits": _normalize_fs_commits(d.get("commits"))}
        except RuntimeError as err:
            if "unsupported slotfs op" not in str(err).lower():
                raise
        rev = f"{base_ref}..HEAD" if base_ref is not None else "HEAD"
        res = self._git_exec(params, ["log", "--reverse", "--format=%x1e%H%x1f%P%x1f%B", rev, "--"])
        return {"commits": _parse_commit_log(str(res.get("stdout") or ""))}

    def compare_commits(self, params: dict[str, Any]) -> dict[str, Any]:
        base_oid = _validate_git_arg(params.get("base_oid"), "base_oid")
        head_oid = _validate_git_arg(params.get("head_oid"), "head_oid")
        max_bytes = (
            int(params["max_bytes"])
            if params.get("max_bytes") is not None
            else 4 * 1024 * 1024
        )
        try:
            d = self._fs(
                str(params["project_root"]),
                "compare",
                str(params.get("workspace_id") or ""),
                {"base_oid": base_oid, "head_oid": head_oid, "max_bytes": max_bytes},
            )
            if bool(d.get("truncated")):
                raise RuntimeError("compare_commits diff truncated (exceeded max_bytes)")
            return {"files": _parse_unified_diff(str(d.get("diff") or ""))}
        except RuntimeError as err:
            if "unsupported slotfs op" not in str(err).lower():
                raise
        res = self._git_exec(
            params,
            ["diff", "-M", "--no-color", "--no-ext-diff", base_oid, head_oid, "--"],
        )
        return {"files": _parse_unified_diff(str(res.get("stdout") or ""))}

    def fetch(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_remote = params.get("remote")
        remote = "origin" if raw_remote is None else _validate_git_arg(raw_remote, "remote")
        ref = _validate_git_arg(params.get("ref"), "ref")
        self._git_exec(params, ["fetch", "--", remote, ref], mut=True, op="fetch")
        return {"ok": True}

    def checkout(self, params: dict[str, Any]) -> dict[str, Any]:
        branch = _validate_git_arg(params.get("branch"), "branch")
        raw_sp = params.get("start_point")
        start_point = _validate_git_arg(raw_sp, "start_point") if raw_sp is not None else ""
        create = bool(params.get("create", False))
        args = ["checkout", *(["-B"] if create else ()), branch, *([start_point] if start_point else ())]
        self._git_exec(params, args, mut=True, op="checkout")
        return {"ok": True, "branch": branch}

    def is_ancestor(self, params: dict[str, Any]) -> dict[str, Any]:
        anc = _validate_git_arg(params.get("ancestor_ref"), "ancestor_ref")
        raw_desc = params.get("descendant_ref")
        desc = "HEAD" if raw_desc is None else _validate_git_arg(raw_desc, "descendant_ref")
        res = self._git_exec(
            params,
            ["merge-base", "--is-ancestor", anc, desc],
            check=False,
        )
        rc = int(res["exit_code"])
        if rc in (0, 1):
            return {"is_ancestor": rc == 0}
        raise RuntimeError(str(res.get("stderr") or res.get("stdout") or "git merge-base failed").strip())

    def rebase(self, params: dict[str, Any]) -> dict[str, Any]:
        onto_ref = _validate_git_arg(params.get("onto_ref"), "onto_ref")
        res = self._git_exec(params, ["rebase", onto_ref], check=False, mut=True, op="rebase")
        return {
            "exit_code": int(res["exit_code"]),
            "stdout": str(res.get("stdout") or ""),
            "stderr": str(res.get("stderr") or ""),
        }

    def push(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_remote = params.get("remote")
        remote = "origin" if raw_remote is None else _validate_git_arg(raw_remote, "remote")
        branch = _validate_git_arg(params.get("branch"), "branch")
        force = bool(params.get("force_with_lease", False))
        self._git_exec(
            params,
            ["push", *(["--force-with-lease"] if force else ()), "--", remote, branch],
            mut=True,
            op="push",
        )
        return {"ok": True}

    def park(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        wid = str(params["workspace_id"])
        holder = str(params["holder"])
        reason = params.get("reason")
        d = self._op([
            "park",
            wid,
            "--holder",
            holder,
            *(["--reason", str(reason)] if reason else ()),
            "--json",
        ])
        return _lease_dict(str(d.get("slot_id") or wid), root, holder, state="parked")

    def _find_circuit_breaker(
        self,
        *,
        repo: str,
        workspace_id: str,
        state_dir: Path | None = None,
        branch: str | None = None,
    ) -> dict[str, Any] | None:
        sd = state_dir or self._state_dir or _default_state_dir({})
        if sd is None:
            return None
        bd = sd / "circuit-breakers"
        if not bd.is_dir():
            return None
        if _is_path_link(sd) or _is_path_link(bd):
            raise PermissionError(f"symlink disallowed: {bd}")
        for p in sorted(bd.glob("*.json")):
            if _is_path_link(p):
                raise PermissionError(f"symlink disallowed: {p}")
            try:
                rec = json.loads(p.read_text(encoding="utf-8"))
            except (OSError, ValueError):
                continue
            if not isinstance(rec, Mapping):
                continue
            if repo and rec.get("repo") != repo:
                continue
            if (workspace_id and rec.get("workspace_id") == workspace_id) or (
                branch and rec.get("branch") == branch
            ):
                return dict(rec)
        return None

    def _has_valid_receipt(
        self,
        *,
        state_dir: Path,
        repo: str,
        branch: str | None,
        head_sha: str,
        holder_session_sha256: str | None = None,
    ) -> bool:
        if not repo or not _SHA40_RE.fullmatch(head_sha):
            return False
        receipts_dir = state_dir / "gate-receipts"
        if _is_path_link(state_dir) or _is_path_link(receipts_dir):
            raise PermissionError(f"symlink disallowed: {receipts_dir}")

        def _read_rec(p: Path) -> dict[str, Any] | None:
            if _is_path_link(p):
                raise PermissionError(f"symlink disallowed: {p}")
            if not p.is_file():
                return None
            data = json.loads(p.read_text(encoding="utf-8"))
            if not isinstance(data, dict):
                raise ValueError(f"corrupt state JSON: {p}")
            return data

        sh = head_sha.lower()
        if branch:
            st_key = _sha256_str(f"{repo}\n{branch}")
            st = _read_rec(receipts_dir / f"staging-{st_key}.json")
            if st is not None:
                return str(st.get("latest_verified_tip") or "").lower() == sh
        rc_key = _sha256_str(f"{repo}\n{head_sha}")
        rec = _read_rec(receipts_dir / f"{rc_key}.json")
        if rec is None and head_sha != sh:
            rec = _read_rec(receipts_dir / f"{_sha256_str(f'{repo}\n{sh}')}.json")
        if not rec:
            return False
        if not rec.get("allow_release") or rec.get("repo") != repo:
            return False
        if str(rec.get("head_sha") or "").lower() != sh:
            return False
        if rec.get("status") not in ("MERGED", "READY_NO_MERGE", "NEEDS_OWNER"):
            return False
        ov_sha = rec.get("override_session_sha256")
        if ov_sha and ov_sha != holder_session_sha256:
            return False
        return True

    def release(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        wid = str(params["workspace_id"])
        holder = str(params["holder"])
        discard = bool(params.get("discard", False))
        if not discard:
            repo = str(params.get("repo") or self._repo or "")
            raw_sd = params.get("state_dir") or (
                params["context"].get("state_dir")
                if isinstance(params.get("context"), Mapping)
                else None
            )
            sd = (
                Path(str(raw_sd)).expanduser()
                if raw_sd
                else (self._state_dir or _default_state_dir({}))
            )
            branch = str(params.get("branch") or "") or None
            if cb := self._find_circuit_breaker(
                repo=repo, workspace_id=wid, state_dir=sd, branch=branch
            ):
                raise RuntimeError(f"CIRCUIT_BREAKER: pr={cb.get('pr')}")
            require_receipt = bool(params.get("pr_gate_required", True)) and not bool(
                params.get("receipt_verified", False)
            )
            if require_receipt:
                if sd is None or not repo:
                    raise RuntimeError("RECEIPT_MISSING")
                head_sha = str(params.get("head_sha") or "").strip()
                holder_session_sha256 = (
                    _sha256_str(str(params["session_id"]))
                    if params.get("session_id")
                    else None
                )
                slot_branch: str | None = None
                if not _SHA40_RE.fullmatch(head_sha) or not branch:
                    st_res = self._op(["status", "--project", root, "--json"])
                    for slot in st_res.get("slots") or ():
                        if not isinstance(slot, Mapping):
                            continue
                        sid = str(
                            slot.get("slot_id") or slot.get("slot") or slot.get("id") or ""
                        ).strip()
                        if not sid or not _slot_match(sid, wid):
                            continue
                        slot_branch = _slot_branch(slot) or None
                        if ss := str(slot.get("session_sha256") or "").strip():
                            holder_session_sha256 = ss
                        if not _SHA40_RE.fullmatch(head_sha):
                            cand = str(slot.get("head_sha") or "").strip()
                            if not cand:
                                for repo_ent in slot.get("repos") or ():
                                    if isinstance(repo_ent, Mapping) and str(
                                        repo_ent.get("head_sha") or ""
                                    ).strip():
                                        cand = str(repo_ent["head_sha"]).strip()
                                        break
                            if cand:
                                head_sha = cand
                        break
                if not _SHA40_RE.fullmatch(head_sha) and self._load_token(wid):
                    rp = self._git_exec(params, ["rev-parse", "HEAD"], check=False)
                    if int(rp.get("exit_code", 1)) == 0:
                        cand = str(rp.get("stdout") or "").strip()
                        if _SHA40_RE.fullmatch(cand):
                            head_sha = cand
                if not self._has_valid_receipt(
                    state_dir=sd,
                    repo=repo,
                    branch=branch or slot_branch,
                    head_sha=head_sha,
                    holder_session_sha256=holder_session_sha256,
                ):
                    raise RuntimeError("RECEIPT_MISSING")
        self._op([
            "release",
            wid,
            "--holder",
            holder,
            *(["--discard"] if discard else ()),
            "--json",
        ])
        self._drop_token(wid)
        return {"ok": True, "workspace_id": wid, "released": True}

    def guard_eval(self, params: dict[str, Any]) -> dict[str, Any]:
        ts = _norm_tool_name(params.get("tool_name"))
        raw_tokens = params.get("tokens")
        tokens = (
            [str(t) for t in raw_tokens]
            if isinstance(raw_tokens, Sequence) and not isinstance(raw_tokens, (str, bytes))
            else []
        )
        args = params.get("args")
        ctx = params.get("context")
        ctx_map = ctx if isinstance(ctx, Mapping) else {}
        td = _norm_lower(self._tokens_dir) if self._tokens_dir is not None else ""
        if not td and ctx_map.get("state_dir"):
            td = _norm_lower(Path(str(ctx_map["state_dir"])) / "agent-devcontainers-tokens")

        _dec = lambda a, r, **kw: {"decision": _guard_decision(a, r, **kw)}
        if _has_lt(args):
            return _dec("deny", "secret (lease_token)")

        is_ro = ts in _RO_SEARCH_LIST_TOOLS
        is_test = (not is_ro) and _is_test_cmd(tokens, args)
        for raw in _extract_strings(tokens, args, paths_only=is_ro):
            lo = raw.replace("\\", "/").lower()
            if td and (lo == td or lo.startswith(td + "/") or td in lo):
                return _dec("deny", "protected lease token")
            hit = _is_protected_path(lo, "") if is_ro else (
                any(k in lo for k in _PROTECTED_PATH_TOKENS) or ".devcontainer/agent-devcontainer/agent.env" in lo
                if is_test else _is_protected_path(lo, "") or any(k in lo for k in _PROTECTED_TOKENS)
            )
            if hit:
                return _dec("deny", "protected engine state")

        if bool(ctx_map.get("is_coordinator")) and (ts in _SLOT_COORD_MUT_TOOLS or (ts in _SLOT_EXEC_TOOLS and _is_slot_exec_mutating(tokens, args))):
            return _dec("deny", "coordinator barrier")

        if ts in _SLOT_MCP_BIND_TOOLS and isinstance(args, Mapping):
            eff = str(ctx_map.get("root_session_id") or ctx_map.get("session_id") or "").strip()
            ctx_sid = str(ctx_map.get("session_id") or "").strip()
            if not eff:
                return _dec("deny", f"missing root_session_id for {ts}")
            rw: dict[str, Any] = {}
            for fld in (("holder", "session_id") if ts in ("acquire", "resume", "slot_acquire", "slot_resume") else ("holder",)):
                val = args.get(fld)
                if val is None or (isinstance(val, str) and not val.strip()):
                    rw[fld] = eff
                elif not isinstance(val, str):
                    return _dec("deny", f"invalid {fld} for {ts} (omit {fld} or pass your own session id)")
                elif (sv := val.strip()) != eff:
                    if (ctx_sid and sv == ctx_sid) or (fld == "holder" and sv.lower() in _GENERIC_HOLDERS):
                        rw[fld] = eff
                    else:
                        return _dec("deny", f"foreign {fld} {sv!r} for {ts} (expected {eff!r}; omit {fld} or pass your own session id)")
            if rw:
                return _dec("rewrite", f"bind {ts} to session", rewritten_args=rw)

        di = next((i for i, a in enumerate(tokens) if a.rsplit("/", 1)[-1] == _DE), -1)
        if di >= 0 and di + 1 < len(tokens) and tokens[di + 1].rsplit("/", 1)[-1] == _DE:
            di += 1
        if di < 0 or di + 1 >= len(tokens):
            return {"decision": None}

        if tokens[di + 1] == "operator" and di + 2 < len(tokens):
            sub, rest = tokens[di + 2], tokens[di + 3 :]
        else:
            sub, rest = tokens[di + 1], tokens[di + 2 :]

        if sub == "acquire":
            eff = str(ctx_map.get("root_session_id") or ctx_map.get("session_id") or "").strip()
            ctx_sid = str(ctx_map.get("session_id") or "").strip()
            if not eff:
                return {
                    "decision": _guard_decision(
                        "deny", "missing root_session_id for devcontainer-orchestrator acquire"
                    )
                }
            sv: list[str] = []
            hv: list[str] = []
            h_spans: list[tuple[int, int]] = []
            j = 0
            while j < len(rest):
                tk = rest[j]
                if tk == "--session":
                    sv.append(rest[j + 1] if j + 1 < len(rest) else "")
                    j += 2
                    continue
                if tk.startswith("--session="):
                    sv.append(tk[10:])
                elif tk == "--holder":
                    hv.append(rest[j + 1] if j + 1 < len(rest) else "")
                    h_spans.append((j, j + (2 if j + 1 < len(rest) else 1)))
                    j += 2
                    continue
                elif tk.startswith("--holder="):
                    hv.append(tk[9:])
                    h_spans.append((j, j + 1))
                j += 1
            if len(sv) > 1:
                return {
                    "decision": _guard_decision(
                        "deny", "duplicate --session in devcontainer-orchestrator acquire"
                    )
                }
            if len(sv) == 1 and sv[0].strip() != eff:
                return {
                    "decision": _guard_decision(
                        "deny", f"spoofed --session (expected {eff!r})"
                    )
                }
            if len(hv) > 1:
                return {
                    "decision": _guard_decision(
                        "deny", "duplicate --holder in devcontainer-orchestrator acquire"
                    )
                }
            rewrite_holder = False
            if len(hv) == 1:
                h_val = hv[0].strip()
                if h_val != eff:
                    if not h_val or (ctx_sid and h_val == ctx_sid) or h_val.lower() in _GENERIC_HOLDERS:
                        rewrite_holder = True
                    else:
                        return {
                            "decision": _guard_decision(
                                "deny",
                                f"foreign holder {h_val!r} for devcontainer-orchestrator acquire (expected {eff!r}; omit --holder or pass your own session id)",
                            )
                        }
            if "--ephemeral" in rest and not sv:
                return {
                    "decision": _guard_decision(
                        "deny",
                        f"devcontainer-orchestrator acquire --ephemeral requires --session {eff!r}",
                    )
                }
            if "--ephemeral" in rest and not rewrite_holder:
                return {"decision": _guard_decision("ask", "ephemeral")}
            if not sv or rewrite_holder:
                offset = len(tokens) - len(rest)
                rw_tokens = list(tokens[:offset])
                if rewrite_holder and h_spans:
                    start, end = h_spans[0]
                    rw_tokens.extend(rest[:start])
                    rw_tokens.extend(["--holder", eff])
                    rw_tokens.extend(rest[end:])
                else:
                    rw_tokens.extend(rest)
                if not sv:
                    rw_tokens.extend(["--session", eff])
                reason = (
                    "bind --holder and inject --session"
                    if (rewrite_holder and not sv)
                    else ("bind --holder to session" if rewrite_holder else "inject --session")
                )
                return {
                    "decision": _guard_decision(
                        "rewrite",
                        reason,
                        rewritten_command=shlex.join(rw_tokens),
                    )
                }
        if (
            (sub == "release" and "--discard" in rest)
            or (sub == "rescue" and "purge" in rest)
            or sub in ("auth-unlock", "pause", "quota")
        ):
            return {"decision": _guard_decision("ask", sub)}
        if sub == "park" and not any(x == "--reason" or x.startswith("--reason=") for x in rest):
            return {"decision": _guard_decision("ask", "park")}
        if sub == "exec" and any(x == "--lease-token" or x.startswith("--lease-token=") for x in rest):
            return {"decision": _guard_decision("ask", "direct devcontainer-orchestrator exec")}
        return {"decision": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(
        AgentDevcontainersOrchestratorApp,
        "delivery-gate agent-devcontainers-orchestrator workspace app",
        argv,
    )


if __name__ == "__main__":
    raise SystemExit(main())
