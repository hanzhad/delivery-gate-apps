"""Pure stdlib git-worktree WorkspacePort and guard app (api_version: 1)."""

from __future__ import annotations

import hashlib
import json
import os
import posixpath
import re
import secrets
import shutil
import stat
import subprocess
import sys
from functools import lru_cache
from pathlib import Path
from typing import Any, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, run_cli  # noqa: E402

_BLK = (".git", ".delivery-gate")
_BP = re.compile(r"^(?://wsl(?:\.localhost|\$)|/mnt/[a-zA-Z]/)", re.I)
_SAFE_SLUG = re.compile(r"[^A-Za-z0-9._-]+")
_SHA40_RE = re.compile(r"^[0-9a-fA-F]{40}$")
_HUNK_RE = re.compile(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")
_GIT_HDR_RE = re.compile(r'^diff --git ("(?:[^"\\]|\\.)*"|a/.+?) ("(?:[^"\\]|\\.)*"|b/.+)$')
_MUTATING_TOOLS = frozenset(
    "write_file edit_file write_to_file replace_file_content multi_replace_file_content "
    "delete_file move_file create_file notebook_edit".split()
)
_MUTATING_CMDS = frozenset(
    "rm mv cp tee chmod chown ln touch mkdir rmdir truncate dd install patch mktemp".split()
)
_PWSH_MUTATING_CMDS = frozenset(
    "set-content add-content out-file new-item remove-item copy-item move-item rename-item clear-content tee-object".split()
)
_MUTATING_GIT = frozenset(
    "add commit apply checkout switch restore reset clean rebase merge cherry-pick revert rm mv push".split()
)
_REDIR_OPS = frozenset((">", ">>", ">|", "&>", "1>", "2>", "1>>", "2>>"))
_REDIR_PREFIX_RE = re.compile(r"^(?:[12]?(?:>>|>\|)|&>>?|[12]?>)(\S.*)$")
_FD_DUP_RE = re.compile(r"^[12]?>&\d+$")
_CMD_ARG_KEYS = ("CommandLine", "commandLine", "command", "cmd", "argv")
_SHELL_OPS = frozenset(("&&", "||", ";", "|", "&", "\n"))
_SHELL_BINS = frozenset(("sh", "bash", "dash", "zsh"))
_PWSH_BINS = frozenset(("pwsh", "powershell"))
_PY_BIN_RE = re.compile(r"^python(?:3(?:\.\d+)?)?(?:\.exe)?$", re.I)
_PATH_ARG_KEYS = (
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


def _sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def _sha256_str(text: str) -> str:
    return _sha256_bytes(text.encode("utf-8")) if text else ""


def _is_path_link(path: Path) -> bool:
    return path.is_symlink() or bool(getattr(path, "is_junction", lambda: False)())


def _slug(value: str) -> str:
    cleaned = _SAFE_SLUG.sub("__", value.strip()).replace("..", "_").strip("._")
    if not cleaned:
        raise ValueError(f"bad key: {value!r}")
    return cleaned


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


@lru_cache(maxsize=512)
def _glob_re(pat: str) -> re.Pattern[str]:
    tok = {"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
    return re.compile(
        "^"
        + re.sub(
            r"\*\*/|\*\*|\*|\?|.",
            lambda m: tok.get(m.group(0), re.escape(m.group(0))),
            pat,
        )
        + "$"
    )


def _match_glob(path: str, pattern: str) -> bool:
    norm, pat = _norm_path(path), _norm_path(pattern)
    return bool(_glob_re(pat).match(norm if "/" in pat else norm.rsplit("/", 1)[-1]))


def _run_proc(
    cmd: Sequence[str],
    *,
    cwd: str | None = None,
    timeout: float | None = None,
    text: bool = True,
) -> subprocess.CompletedProcess[Any]:
    return subprocess.run(
        list(cmd),
        cwd=cwd,
        capture_output=True,
        text=text,
        **({"encoding": "utf-8", "errors": "replace"} if text else {}),
        timeout=timeout,
        check=False,
    )


def _git(cwd: Path, *args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
    proc = _run_proc(["git", "-C", str(cwd), *args], text=True)
    if check and proc.returncode != 0:
        raise RuntimeError(proc.stderr.strip() or proc.stdout.strip() or "git error")
    return proc


def _branch(wt: Path) -> str:
    proc = _git(wt, "symbolic-ref", "--short", "HEAD", check=False)
    return proc.stdout.strip() if proc.returncode == 0 else ""


def _is_ancestor(repo: Path, anc: str, desc: str) -> bool:
    return _git(repo, "merge-base", "--is-ancestor", anc, desc, check=False).returncode == 0


def _ls_files(wt: Path) -> list[str]:
    return _git(wt, "ls-files", "-co", "--exclude-standard").stdout.splitlines()


def _not_blocked(path: str) -> bool:
    return bool(path) and path.split("/", 1)[0] not in _BLK


def _base_ref(repo: Path, default_branch: str) -> str:
    for cand in (f"origin/{default_branch}", default_branch, "HEAD"):
        if _git(repo, "rev-parse", "--verify", "--quiet", cand, check=False).returncode == 0:
            return cand
    return default_branch


def _is_main_ws(workspace_id: str) -> bool:
    return workspace_id in ("@main", "main", "")


def _clean_raw_root(raw: str) -> str:
    norm = raw.strip().replace("\\", "/")
    if not norm or _BP.match(norm) or ".." in norm.split("/"):
        raise ValueError(f"disallowed path: {raw!r}")
    return norm


def _parts(rel: str) -> list[str]:
    ps = [p for p in rel.strip().replace("\\", "/").split("/") if p not in ("", ".")]
    if not ps or rel.lstrip().startswith("/") or ".." in ps or ps[0] in _BLK:
        raise PermissionError(f"blocked path: {rel!r}")
    return ps


def _safe_path(base: Path, rel: str, allow_dir: bool = False) -> Path:
    ps = _parts(rel)
    base_real = os.path.normcase(os.path.realpath(base))
    cur = base
    for part in ps:
        cur = cur / part
        if _is_path_link(cur):
            raise PermissionError(f"symlink disallowed: {cur}")
    target_real = os.path.normcase(os.path.realpath(cur))
    if not (
        target_real.startswith(base_real + os.sep)
        or (allow_dir and target_real == base_real)
    ):
        raise PermissionError(f"path escapes worktree: {rel!r}")
    return cur


def _cas_check(target: Path, expected_sha256: str | None) -> bytes | None:
    cur = target.read_bytes() if target.is_file() else None
    if expected_sha256 and (
        cur is None or _sha256_bytes(cur) != expected_sha256.lower()
    ):
        raise RuntimeError("CAS mismatch")
    return cur


def _atomic_write_bytes(path: Path, data: bytes) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.parent / f".wt-{os.getpid()}-{secrets.token_hex(6)}"
    try:
        tmp.write_bytes(data)
        if path.exists():
            os.chmod(tmp, stat.S_IMODE(path.stat().st_mode))
        os.replace(tmp, path)
    except BaseException:
        if tmp.exists():
            tmp.unlink()
        raise


def _normalize_edit(edit: Mapping[str, Any]) -> tuple[str, str, bool]:
    old = (
        edit["old_string"]
        if "old_string" in edit
        else edit.get("old", edit.get("target", ""))
    )
    new = (
        edit["new_string"]
        if "new_string" in edit
        else edit.get("new", edit.get("replacement", ""))
    )
    return str(old), str(new), bool(edit.get("replace_all", False))


def _norm_lower(path: Any) -> str:
    return str(path).replace("\\", "/").rstrip("/").lower()


def _default_state_dir(env: Mapping[str, str]) -> Path:
    if env.get("state_dir"):
        return Path(env["state_dir"]).expanduser()
    if os.environ.get("PR_GATE_STATE_DIR"):
        return Path(os.environ["PR_GATE_STATE_DIR"]).expanduser()
    home = env.get("home_dir") or os.environ.get("DELIVERY_GATE_HOME")
    if home:
        return Path(home).expanduser() / "state"
    return Path.home() / ".delivery-gate" / "state"


class _LocalState:
    """Minimal atomic 0600 JSON lease & receipt reader."""

    def __init__(self, state_dir: Path) -> None:
        self.state_dir = state_dir
        self.local_leases_dir = state_dir / "local-leases"
        self.worktrees_dir = state_dir / "worktrees"
        self.receipts_dir = state_dir / "gate-receipts"
        self.breakers_dir = state_dir / "circuit-breakers"

    def _no_links(self, *paths: Path) -> None:
        for p in paths:
            if _is_path_link(p):
                raise PermissionError(f"symlink disallowed: {p}")

    def local_lease_path(self, workspace_id: str) -> Path:
        return self.local_leases_dir / f"{_slug(workspace_id)}.json"

    def worktree_path(self, repo_key: str, workspace_id: str) -> Path:
        return self.worktrees_dir / _slug(repo_key) / _slug(workspace_id)

    def read_json(self, path: Path) -> dict[str, Any] | None:
        self._no_links(self.state_dir, path.parent, path)
        if not path.is_file():
            return None
        data = json.loads(path.read_text(encoding="utf-8"))
        if not isinstance(data, dict):
            raise ValueError(f"corrupt state JSON: {path}")
        return data

    def write_json(self, path: Path, payload: Mapping[str, Any]) -> Path:
        parent = path.parent
        self._no_links(self.state_dir, parent, path)
        parent.mkdir(parents=True, exist_ok=True)
        try:
            os.chmod(parent, 0o700)
        except OSError:
            pass
        self._no_links(parent, path)
        tmp = parent / f".t-{os.getpid()}-{secrets.token_hex(6)}"
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as fh:
                if (fchmod := getattr(os, "fchmod", None)) is not None:
                    fchmod(fh.fileno(), 0o600)
                json.dump(dict(payload), fh, sort_keys=True)
                fh.write("\n")
                fh.flush()
                os.fsync(fh.fileno())
            os.replace(tmp, path)
        except BaseException:
            if tmp.exists():
                try:
                    tmp.unlink()
                except OSError:
                    pass
            raise
        return path

    def read_local_lease(self, workspace_id: str) -> dict[str, Any] | None:
        return self.read_json(self.local_lease_path(workspace_id))

    def save_local_lease(self, workspace_id: str, data: Mapping[str, Any]) -> Path:
        return self.write_json(self.local_lease_path(workspace_id), data)

    def delete_local_lease(self, workspace_id: str) -> bool:
        path = self.local_lease_path(workspace_id)
        self._no_links(self.state_dir, path.parent, path)
        try:
            path.unlink()
            return True
        except FileNotFoundError:
            return False

    def find_circuit_breaker(
        self, *, repo: str, branch: str | None = None, workspace_id: str | None = None
    ) -> dict[str, Any] | None:
        if not self.breakers_dir.is_dir():
            return None
        self._no_links(self.state_dir, self.breakers_dir)
        for p in sorted(self.breakers_dir.glob("*.json")):
            rec = self.read_json(p)
            if not rec:
                continue
            if repo and rec.get("repo") != repo:
                continue
            if (branch and rec.get("branch") == branch) or (
                workspace_id and rec.get("workspace_id") == workspace_id
            ):
                return rec
        return None

    def has_valid_receipt(
        self,
        *,
        repo: str,
        branch: str | None,
        head_sha: str,
        holder_session_sha256: str | None = None,
    ) -> bool:
        if not repo or not _SHA40_RE.fullmatch(head_sha):
            return False
        sh = head_sha.lower()
        if branch:
            st_key = _sha256_str(f"{repo}\n{branch}")
            st = self.read_json(self.receipts_dir / f"staging-{st_key}.json")
            if st is not None:
                return str(st.get("latest_verified_tip") or "").lower() == sh
        rc_key = _sha256_str(f"{repo}\n{head_sha}")
        rec = self.read_json(self.receipts_dir / f"{rc_key}.json")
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


def _lease_dict(
    workspace_id: str,
    project_root: Path,
    holder: str,
    session_sha256: str,
    branch: str,
    state: str,
    worktree_path: Path | None,
) -> dict[str, Any]:
    return {
        "workspace_id": workspace_id,
        "project_root": str(project_root),
        "holder": holder,
        "session_sha256": session_sha256,
        "branch": branch,
        "state": state,
        "worktree_path": str(worktree_path) if worktree_path is not None else None,
    }


def _extract_token_path(tok: str) -> str | None:
    if not tok or tok.startswith("-") or tok in _REDIR_OPS or _FD_DUP_RE.match(tok):
        return None
    if m := _REDIR_PREFIX_RE.match(tok):
        return m.group(1)
    return tok


def _tokenize_shell(text: str) -> list[tuple[str, bool]]:
    out, buf, q, wp, i, n = [], [], False, False, 0, len(text)

    def flush() -> None:
        nonlocal q, wp
        if buf or q:
            out.append(("".join(buf), q))
            buf.clear()
            q = wp = False

    while i < n:
        ch = text[i]
        if ch in " \t\r":
            flush()
            i += 1
        elif ch in "'\"":
            q, qc, i = True, ch, i + 1
            while i < n and text[i] != qc:
                if qc == '"' and text[i] == "\\" and i + 1 < n and text[i + 1] in '"\\$`\n':
                    buf.append(text[i + 1])
                    i += 2
                else:
                    buf.append(text[i])
                    i += 1
            if i < n:
                i += 1
        elif ch == "\\" and i + 1 < n:
            if wp or (not q and len(buf) == 2 and buf[0].isalpha() and buf[1] == ":"):
                wp = True
                buf.append(ch)
                i += 1
            else:
                q = True
                buf.append(text[i + 1])
                i += 2
        elif ch in "\n;":
            flush()
            out.append((ch, False))
            i += 1
        elif ch in "&|":
            flush()
            op = "&>" if ch == "&" and text[i + 1 : i + 2] == ">" else (ch * 2 if text[i + 1 : i + 2] == ch else ch)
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


def _split_shell_pairs(pairs: Sequence[tuple[str, bool]]) -> list[list[tuple[str, bool]]]:
    segs: list[list[tuple[str, bool]]] = []
    cur: list[tuple[str, bool]] = []
    for tok, q in pairs:
        if not q and tok in _SHELL_OPS:
            if cur:
                segs.append(cur)
                cur = []
        else:
            cur.append((tok, q))
    if cur:
        segs.append(cur)
    return segs


def _unwrap_seg_pairs(
    pairs: Sequence[tuple[str, bool]],
) -> tuple[list[tuple[str, bool]], list[list[tuple[str, bool]]] | None]:
    cur = list(pairs)
    for _ in range(8):
        if not cur:
            return [], None
        exe = cur[0][0].replace("\\", "/").rsplit("/", 1)[-1].lower()
        if exe == "env":
            i = 1
            while i < len(cur) and (cur[i][0].startswith("-") or ("=" in cur[i][0] and not cur[i][0].startswith("="))):
                if cur[i][0] in ("-u", "--unset", "-C", "--chdir"):
                    i += 2
                elif cur[i][0] in ("-S", "--split-string") and i + 1 < len(cur):
                    cur = _tokenize_shell(cur[i + 1][0]) + cur[i + 2 :]
                    break
                else:
                    i += 1
            else:
                cur = cur[i:]
            continue
        if exe.removesuffix(".exe") in _SHELL_BINS:
            i = 1
            while i < len(cur) and cur[i][0] != "--":
                tok = cur[i][0]
                if tok in ("-o", "+o"):
                    i += 2
                elif tok.startswith("-") and not tok.startswith("--") and "c" in tok[1:] and i + 1 < len(cur):
                    return [], _split_shell_pairs(_tokenize_shell(cur[i + 1][0]))
                elif len(tok) > 1 and tok[0] in "-+":
                    i += 1
                else:
                    break
            if i < len(cur) and cur[i][0] == "--":
                i += 1
            cur = cur[i:]
            continue
        if exe.removesuffix(".exe") in _PWSH_BINS:
            i = 1
            while i < len(cur):
                lo = cur[i][0].lower()
                if lo in ("-command", "-c") and i + 1 < len(cur):
                    inner_text = (
                        cur[i + 1][0]
                        if i + 2 == len(cur)
                        else " ".join(t for t, _ in cur[i + 1 :])
                    )
                    return [], _split_shell_pairs(_tokenize_shell(inner_text))
                if lo in ("-file", "-f"):
                    i += 1
                    break
                i += 2 if lo in ("-executionpolicy", "-ep") else (1 if lo.startswith("-") else 0)
                if not lo.startswith("-"):
                    break
            cur = cur[i:]
            continue
        break
    return cur, None


def _collect_command_segs(tokens: Sequence[str], args: Any) -> list[list[tuple[str, bool]]]:
    toks = [t for t in tokens if isinstance(t, str)]
    if toks:
        return _split_shell_pairs([(t, False) for t in toks])
    if isinstance(args, Mapping):
        for key in _CMD_ARG_KEYS:
            val = args.get(key)
            if isinstance(val, str) and val.strip():
                return _split_shell_pairs(_tokenize_shell(val))
            if isinstance(val, Sequence) and not isinstance(val, (str, bytes)) and val:
                return _split_shell_pairs([(str(x), False) for x in val if isinstance(x, str)])
    elif isinstance(args, Sequence) and not isinstance(args, (str, bytes)):
        return _split_shell_pairs([(str(x), False) for x in args if isinstance(x, str)])
    return []


def _expand_segs(segs: Sequence[Sequence[tuple[str, bool]]], depth: int = 0) -> list[list[tuple[str, bool]]]:
    if depth >= 8:
        return [list(s) for s in segs if s]
    out: list[list[tuple[str, bool]]] = []
    for seg in segs:
        if not seg:
            continue
        cur, inner = _unwrap_seg_pairs(seg)
        if inner is not None:
            out.extend(_expand_segs(inner, depth + 1))
        elif cur:
            out.append(cur)
    return out


def _extract_seg_paths(seg: Sequence[tuple[str, bool]]) -> list[str]:
    if not seg:
        return []
    cmd = seg[0][0].replace("\\", "/").rsplit("/", 1)[-1].lower().removesuffix(".exe")
    inline_flags: tuple[str, ...] = ()
    if _PY_BIN_RE.match(cmd):
        inline_flags = ("-c",)
    elif cmd in ("node", "ruby", "perl"):
        inline_flags = ("-e", "-p", "--eval")
    paths: list[str] = []
    i = 1
    while i < len(seg):
        tok = seg[i][0]
        if inline_flags and tok in inline_flags and i + 1 < len(seg):
            i += 2
            continue
        if extracted := _extract_token_path(tok):
            paths.append(extracted)
        i += 1
    return paths


def _extract_guard_paths(tokens: Sequence[str], args: Any) -> list[str]:
    paths: list[str] = []
    for seg in _expand_segs(_collect_command_segs(tokens, args)):
        paths.extend(_extract_seg_paths(seg))
    if isinstance(args, Mapping):
        for key in _PATH_ARG_KEYS:
            val = args.get(key)
            if isinstance(val, str) and val.strip():
                paths.append(val)
        raw_paths = args.get("paths")
        if isinstance(raw_paths, Sequence) and not isinstance(raw_paths, (str, bytes)):
            for item in raw_paths:
                if isinstance(item, str) and item.strip():
                    paths.append(item)
    return paths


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


def _resolve_guard_path(raw: str, cwd: str) -> str:
    cleaned = raw.replace("\\", "/").strip()
    if cleaned == "~" or cleaned.startswith("~/"):
        cleaned = os.path.expanduser(cleaned).replace("\\", "/")
    is_abs = cleaned.startswith(("/", "~")) or (len(cleaned) >= 2 and cleaned[1] == ":")
    if not is_abs and cwd:
        base_raw = cwd.replace("\\", "/").strip()
        if base_raw == "~" or base_raw.startswith("~/"):
            base_raw = os.path.expanduser(base_raw).replace("\\", "/")
        base = base_raw.rstrip("/")
        joined = f"{base}/{cleaned}" if base else cleaned
    else:
        joined = cleaned
    return posixpath.normpath(joined).rstrip("/").lower()


def _is_seg_mutating(seg: Sequence[tuple[str, bool]]) -> bool:
    if not seg:
        return False
    if any(
        (not q) and (t in _REDIR_OPS or (not _FD_DUP_RE.match(t) and _REDIR_PREFIX_RE.match(t)))
        for t, q in seg
    ):
        return True
    cmd = seg[0][0].replace("\\", "/").rsplit("/", 1)[-1].lower().removesuffix(".exe")
    if cmd in _MUTATING_CMDS or cmd in _PWSH_MUTATING_CMDS:
        return True
    if cmd in ("sed", "perl", "awk") and any(
        a.startswith("-i") or a == "--in-place" or a.startswith("--in-place=")
        for a, _ in seg[1:]
    ):
        return True
    if cmd == "git":
        return _git_subcmd([t for t, _ in seg]) in _MUTATING_GIT
    if _PY_BIN_RE.match(cmd) and "-c" in [t for t, _ in seg[1:]]:
        joined = " ".join(t for t, _ in seg)
        return any(
            k in joined
            for k in ("write", "open(", "unlink", "rmdir", "mkdir", "replace(", "rename(", "rmtree", "chmod")
        )
    return cmd in ("node", "ruby", "perl") and any(f in ("-e", "-p", "--eval") for f, _ in seg[1:])


def _is_mutating_call(tool_name: str, tokens: Sequence[str], args: Any) -> bool:
    tn = tool_name.strip().rsplit(":", 1)[-1].rsplit("__", 1)[-1]
    if tn in _MUTATING_TOOLS:
        return True
    segs = _expand_segs(_collect_command_segs(tokens, args))
    return any(_is_seg_mutating(seg) for seg in segs)


def _is_workspace_release_discard(seg: Sequence[tuple[str, bool]]) -> bool:
    if not seg:
        return False
    cmd = seg[0][0].replace("\\", "/").rsplit("/", 1)[-1].lower().removesuffix(".exe")
    if cmd not in ("delivery-gate", "pr-gate"):
        return False
    has_discard = any(t == "--discard" or t.startswith("--discard=") for t, _ in seg[1:])
    if not has_discard:
        return False
    pos: list[str] = []
    i = 1
    while i < len(seg):
        tok = seg[i][0]
        if tok in ("--config", "-c", "--repo", "--state-dir", "--home-dir", "--project-root"):
            i += 2
            continue
        if tok.startswith("-"):
            i += 1
            continue
        pos.append(tok)
        i += 1
    return pos[:2] == ["workspace", "release"]


class LocalWorktreeApp(StdioApp):
    name = "local-worktree"
    version = "0.3.0"
    provides = ("workspace", "guard")

    def __init__(self) -> None:
        super().__init__()
        self._state = _LocalState(_default_state_dir({}))
        self._worktrees_dir: Path | None = None
        self._default_branch = "main"
        self._repo = ""
        self._configured_root = ""

        self.register("workspace.resolve_project_root", self.resolve_project_root)
        self.register("workspace.writable_roots", self.writable_roots)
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

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        self._state = _LocalState(_default_state_dir(self.env))
        opts = self.config.get("options")
        opts_map = opts if isinstance(opts, Mapping) else {}
        wt_dir = opts_map.get("worktrees_dir")
        if isinstance(wt_dir, str) and wt_dir.strip():
            raw_wt = Path(wt_dir).expanduser()
            proj_root = str(self.config.get("project_root") or "").strip()
            if not raw_wt.is_absolute() and proj_root:
                raw_wt = Path(proj_root) / raw_wt
            self._worktrees_dir = raw_wt
        else:
            self._worktrees_dir = None
        self._default_branch = str(self.config.get("default_branch") or "main")
        self._repo = str(self.config.get("repo") or "")
        self._configured_root = str(self.config.get("project_root") or "")

    def _resolve_root(self, raw_path: str) -> Path:
        return Path(_clean_raw_root(raw_path)).expanduser().resolve(False)

    def _load_lease(
        self,
        project_root: str,
        workspace_id: str,
        *,
        require_active: bool = False,
        holder: str | None = None,
    ) -> tuple[Path, dict[str, Any], Path]:
        root = self._resolve_root(project_root)
        lease = self._state.read_local_lease(workspace_id)
        if not lease or Path(lease["project_root"]).resolve() != root.resolve():
            raise RuntimeError(f"unknown workspace: {workspace_id}")
        if require_active and lease.get("state") != "active":
            raise RuntimeError(f"inactive workspace: {workspace_id}")
        if holder is not None and lease.get("holder") != holder:
            raise PermissionError(f"holder mismatch: {holder!r}")
        wt = Path(lease["worktree_path"])
        if not wt.is_dir():
            raise RuntimeError(f"missing worktree: {wt}")
        return root, lease, wt

    def resolve_project_root(self, params: dict[str, Any]) -> dict[str, Any]:
        raw = str(params.get("raw_path") or "")
        return {"project_root": str(self._resolve_root(raw))}

    def writable_roots(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_pr = str(params.get("project_root") or self._configured_root or "").strip()
        root = self._resolve_root(raw_pr) if raw_pr else None
        if self._worktrees_dir is not None:
            wt_dir = self._worktrees_dir
            if not wt_dir.is_absolute() and root is not None:
                wt_dir = root / wt_dir
            resolved = wt_dir.resolve(False)
        else:
            resolved = self._state.worktrees_dir.expanduser().resolve(False)
        return {"writable_roots": [str(resolved)]}

    def acquire(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        holder = str(params["holder"])
        session_id = params.get("session_id")
        wid = f"wt-{secrets.token_hex(4)}"
        repo_key = self._repo or str(params.get("repo") or "") or root.name
        if self._worktrees_dir is not None:
            base_wt = (
                self._worktrees_dir
                if self._worktrees_dir.is_absolute()
                else root / self._worktrees_dir
            )
            wt = base_wt / _slug(repo_key) / wid
        else:
            wt = self._state.worktree_path(repo_key, wid)
        wt.parent.mkdir(parents=True, exist_ok=True)
        default_br = str(params.get("default_branch") or self._default_branch)
        _git(root, "worktree", "add", "--detach", str(wt), _base_ref(root, default_br))
        ss = _sha256_str(str(session_id or ""))
        self._state.save_local_lease(
            wid,
            {
                "workspace_id": wid,
                "holder": holder,
                "session_sha256": ss,
                "project_root": str(root),
                "worktree_path": str(wt),
                "default_branch": default_br,
                "repo": repo_key,
                "lease_branches": [],
                "state": "active",
            },
        )
        return _lease_dict(wid, root, holder, ss, "", "active", wt)

    def resume(self, params: dict[str, Any]) -> dict[str, Any]:
        wid = str(params["workspace_id"])
        holder = str(params["holder"])
        session_id = params.get("session_id")
        root, lease, wt = self._load_lease(str(params["project_root"]), wid)
        ss = _sha256_str(str(session_id or "")) or str(lease.get("session_sha256") or "")
        lease.update({"holder": holder, "session_sha256": ss, "state": "active"})
        self._state.save_local_lease(wid, lease)
        return _lease_dict(wid, root, holder, ss, _branch(wt), "active", wt)

    def status(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        target_wid = params.get("workspace_id")
        leases_dir = self._state.local_leases_dir
        out: list[dict[str, Any]] = []
        if leases_dir.is_dir():
            for p in sorted(leases_dir.glob("*.json")):
                lease = self._state.read_local_lease(p.stem)
                if not lease:
                    continue
                if Path(lease["project_root"]).resolve() != root.resolve():
                    continue
                if target_wid and lease.get("workspace_id") != target_wid:
                    continue
                wt = Path(lease["worktree_path"])
                br = _branch(wt) if wt.is_dir() else ""
                out.append(
                    _lease_dict(
                        str(lease["workspace_id"]),
                        root,
                        str(lease.get("holder") or ""),
                        str(lease.get("session_sha256") or ""),
                        br,
                        str(lease.get("state") or "active"),
                        wt,
                    )
                )
        return {"leases": out}

    def verify_session_lease(self, params: dict[str, Any]) -> dict[str, Any]:
        session_id = str(params.get("session_id") or "")
        head_ref = str(params.get("head_ref") or "")
        if not session_id:
            return {"valid": False}
        ss = _sha256_str(session_id)
        leases = self.status({"project_root": params["project_root"]})["leases"]
        valid = any(
            lease["state"] == "active"
            and lease["session_sha256"] == ss
            and lease["branch"] == head_ref
            for lease in leases
        )
        return {"valid": valid}

    def exec_cmd(self, params: dict[str, Any]) -> dict[str, Any]:
        wid = str(params["workspace_id"])
        _, lease, wt = self._load_lease(
            str(params["project_root"]), wid, require_active=True
        )
        raw_cmd = params["command"]
        if not isinstance(raw_cmd, Sequence) or isinstance(raw_cmd, (str, bytes)) or not raw_cmd:
            raise ValueError("command must be a non-empty list")
        cwd = params.get("cwd")
        run_cwd = str(_safe_path(wt, str(cwd), allow_dir=True)) if cwd else str(wt)
        timeout = params.get("timeout")
        proc = _run_proc(
            [str(x) for x in raw_cmd],
            cwd=run_cwd,
            timeout=float(timeout) if timeout is not None else None,
            text=True,
        )
        br = _branch(wt)
        df = str(lease.get("default_branch") or self._default_branch)
        branches = list(lease.get("lease_branches") or [])
        if br and br != df and br not in branches:
            lease["lease_branches"] = [*branches, br]
            self._state.save_local_lease(wid, lease)
        return {"exit_code": proc.returncode, "stdout": proc.stdout, "stderr": proc.stderr}

    def fs_read(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        wid = str(params.get("workspace_id") or "")
        rel = str(params["path"])
        offset_line = int(params.get("offset_line") or 1)
        limit_lines = int(params.get("limit_lines") or 400)
        if _is_main_ws(wid):
            target = f"{_base_ref(root, self._default_branch)}:{'/'.join(_parts(rel))}"
            proc = _run_proc(["git", "-C", str(root), "show", target], text=False)
            if proc.returncode != 0:
                msg = proc.stderr.decode("utf-8", errors="replace").strip() or rel
                raise FileNotFoundError(msg)
            data = proc.stdout
        else:
            _, _, wt = self._load_lease(str(root), wid, require_active=True)
            data = _safe_path(wt, rel).read_bytes()
        lines = data.decode("utf-8", errors="replace").splitlines(True)
        start = max(0, offset_line - 1)
        return {
            "ok": True,
            "path": rel,
            "content": "".join(lines[start : start + limit_lines]),
            "sha256": _sha256_bytes(data),
            "total_lines": len(lines),
        }

    def fs_grep(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        wid = str(params.get("workspace_id") or "")
        pattern = str(params["pattern"])
        rel = params.get("path")
        matches: list[dict[str, Any]] = []
        if _is_main_ws(wid):
            extra = ("--", "/".join(_parts(str(rel)))) if rel else ()
            proc = _git(
                root,
                "grep",
                "-nI",
                "-E",
                "-e",
                pattern,
                _base_ref(root, self._default_branch),
                *extra,
                check=False,
            )
            if proc.returncode > 1:
                raise RuntimeError(proc.stderr.strip() or "grep error")
            for ln in proc.stdout.splitlines():
                if ln.count(":") >= 3:
                    parts = ln.split(":", 3)
                    if _not_blocked(parts[1]):
                        matches.append(
                            {"path": parts[1], "line": int(parts[2]), "text": parts[3]}
                        )
        else:
            _, _, wt = self._load_lease(str(root), wid, require_active=True)
            rx = re.compile(pattern)
            candidates = (
                [_safe_path(wt, str(rel))]
                if rel
                else [wt / r for r in _ls_files(wt) if _not_blocked(r)]
            )
            for fp in candidates:
                if fp.is_file() and not _is_path_link(fp):
                    raw = fp.read_bytes()
                    if b"\0" in raw[:8000]:
                        continue
                    rel_path = fp.relative_to(wt).as_posix()
                    for num, line in enumerate(
                        raw.decode("utf-8", errors="replace").splitlines(), 1
                    ):
                        if rx.search(line):
                            matches.append({"path": rel_path, "line": num, "text": line})
        return {"ok": True, "matches": matches[:200], "truncated": len(matches) > 200}

    def fs_glob(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        wid = str(params.get("workspace_id") or "")
        pattern = str(params["pattern"])
        if _is_main_ws(wid):
            raw = _git(
                root, "ls-tree", "-r", "--name-only", _base_ref(root, self._default_branch)
            ).stdout.splitlines()
        else:
            _, _, wt = self._load_lease(str(root), wid, require_active=True)
            raw = _ls_files(wt)
        matched = [p for p in raw if _not_blocked(p) and _match_glob(p, pattern)]
        return {"ok": True, "paths": matched[:500], "truncated": len(matched) > 500}

    def fs_diff(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        wid = str(params.get("workspace_id") or "")
        base_ref = params.get("base_ref")
        if _is_main_ws(wid):
            return {"ok": True, "diff": "", "truncated": False}
        _, lease, wt = self._load_lease(str(root), wid, require_active=True)
        target_ref = str(
            base_ref or _base_ref(root, str(lease.get("default_branch") or self._default_branch))
        )
        diff = _git(wt, "diff", "-M", target_ref).stdout
        return {"ok": True, "diff": diff, "truncated": False}

    def fs_write(self, params: dict[str, Any]) -> dict[str, Any]:
        wid = str(params.get("workspace_id") or "")
        if _is_main_ws(wid):
            raise PermissionError("write read-only @main")
        _, _, wt = self._load_lease(str(params["project_root"]), wid, require_active=True)
        rel = str(params["path"])
        target = _safe_path(wt, rel)
        _cas_check(target, params.get("expected_sha256"))
        raw = str(params["content"]).encode("utf-8")
        _atomic_write_bytes(target, raw)
        return {"ok": True, "path": rel, "sha256": _sha256_bytes(raw), "bytes": len(raw)}

    def fs_edit(self, params: dict[str, Any]) -> dict[str, Any]:
        wid = str(params.get("workspace_id") or "")
        if _is_main_ws(wid):
            raise PermissionError("edit read-only @main")
        edits = params.get("edits")
        if not isinstance(edits, Sequence) or not edits:
            raise ValueError("empty edits")
        _, _, wt = self._load_lease(str(params["project_root"]), wid, require_active=True)
        rel = str(params["path"])
        target = _safe_path(wt, rel)
        cur = _cas_check(target, params.get("expected_sha256"))
        if cur is None:
            raise FileNotFoundError(rel)
        txt = cur.decode("utf-8")
        total = 0
        for edit in edits:
            old, new, replace_all = _normalize_edit(edit)
            cnt = txt.count(old)
            if not old or cnt == 0 or (cnt > 1 and not replace_all):
                raise RuntimeError(f"edit count={cnt}")
            txt = txt.replace(old, new) if replace_all else txt.replace(old, new, 1)
            total += cnt if replace_all else 1
        raw = txt.encode("utf-8")
        _atomic_write_bytes(target, raw)
        return {"ok": True, "path": rel, "sha256": _sha256_bytes(raw), "replacements": total}

    def _git_target(
        self, params: Mapping[str, Any], *, mut: bool, op: str
    ) -> tuple[Path, str, dict[str, Any] | None]:
        root = self._resolve_root(str(params["project_root"]))
        wid = str(params.get("workspace_id") or "")
        if _is_main_ws(wid):
            if mut:
                raise PermissionError(f"{op} read-only @main")
            return root, wid, None
        _, lease, wt = self._load_lease(str(root), wid, require_active=True)
        return wt, wid, lease

    def commit_log(self, params: dict[str, Any]) -> dict[str, Any]:
        cwd, _, _ = self._git_target(params, mut=False, op="commit_log")
        raw_base = params.get("base_ref")
        rev = f"{_validate_git_arg(raw_base, 'base_ref')}..HEAD" if raw_base is not None else "HEAD"
        out = _git(cwd, "log", "--reverse", "--format=%x1e%H%x1f%P%x1f%B", rev, "--").stdout
        return {"commits": _parse_commit_log(out)}

    def compare_commits(self, params: dict[str, Any]) -> dict[str, Any]:
        cwd, _, _ = self._git_target(params, mut=False, op="compare_commits")
        base_oid = _validate_git_arg(params.get("base_oid"), "base_oid")
        head_oid = _validate_git_arg(params.get("head_oid"), "head_oid")
        diff = _git(cwd, "diff", "-M", "--no-color", "--no-ext-diff", base_oid, head_oid, "--").stdout
        return {"files": _parse_unified_diff(diff)}

    def fetch(self, params: dict[str, Any]) -> dict[str, Any]:
        cwd, _, _ = self._git_target(params, mut=True, op="fetch")
        raw_remote = params.get("remote")
        remote = "origin" if raw_remote is None else _validate_git_arg(raw_remote, "remote")
        ref = _validate_git_arg(params.get("ref"), "ref")
        _git(cwd, "fetch", "--", remote, ref)
        return {"ok": True}

    def checkout(self, params: dict[str, Any]) -> dict[str, Any]:
        cwd, wid, lease = self._git_target(params, mut=True, op="checkout")
        branch = _validate_git_arg(params.get("branch"), "branch")
        raw_sp = params.get("start_point")
        start_point = _validate_git_arg(raw_sp, "start_point") if raw_sp is not None else ""
        create = bool(params.get("create", False))
        args = ["checkout", *(["-B"] if create else ()), branch, *([start_point] if start_point else ())]
        _git(cwd, *args)
        if lease is not None:
            df = str(lease.get("default_branch") or self._default_branch)
            branches = list(lease.get("lease_branches") or [])
            if branch != df and branch not in branches:
                lease["lease_branches"] = [*branches, branch]
                self._state.save_local_lease(wid, lease)
        return {"ok": True, "branch": branch}

    def is_ancestor(self, params: dict[str, Any]) -> dict[str, Any]:
        cwd, _, _ = self._git_target(params, mut=False, op="is_ancestor")
        anc = _validate_git_arg(params.get("ancestor_ref"), "ancestor_ref")
        raw_desc = params.get("descendant_ref")
        desc = "HEAD" if raw_desc is None else _validate_git_arg(raw_desc, "descendant_ref")
        proc = _git(cwd, "merge-base", "--is-ancestor", anc, desc, check=False)
        if proc.returncode in (0, 1):
            return {"is_ancestor": proc.returncode == 0}
        raise RuntimeError(proc.stderr.strip() or proc.stdout.strip() or "git merge-base failed")

    def rebase(self, params: dict[str, Any]) -> dict[str, Any]:
        cwd, _, _ = self._git_target(params, mut=True, op="rebase")
        onto_ref = _validate_git_arg(params.get("onto_ref"), "onto_ref")
        proc = _git(cwd, "rebase", onto_ref, check=False)
        return {"exit_code": proc.returncode, "stdout": proc.stdout, "stderr": proc.stderr}

    def push(self, params: dict[str, Any]) -> dict[str, Any]:
        cwd, _, _ = self._git_target(params, mut=True, op="push")
        raw_remote = params.get("remote")
        remote = "origin" if raw_remote is None else _validate_git_arg(raw_remote, "remote")
        branch = _validate_git_arg(params.get("branch"), "branch")
        force = bool(params.get("force_with_lease", False))
        _git(cwd, "push", *(["--force-with-lease"] if force else ()), "--", remote, branch)
        return {"ok": True}

    def park(self, params: dict[str, Any]) -> dict[str, Any]:
        wid = str(params["workspace_id"])
        holder = str(params["holder"])
        reason = params.get("reason")
        root, lease, wt = self._load_lease(str(params["project_root"]), wid, holder=holder)
        lease["state"] = "parked"
        if reason is not None:
            lease["park_reason"] = str(reason)
        self._state.save_local_lease(wid, lease)
        return _lease_dict(
            wid, root, holder, str(lease.get("session_sha256") or ""), _branch(wt), "parked", wt
        )

    def release(self, params: dict[str, Any]) -> dict[str, Any]:
        wid = str(params["workspace_id"])
        holder = str(params["holder"])
        discard = bool(params.get("discard", False))
        root, lease, wt = self._load_lease(str(params["project_root"]), wid, holder=holder)
        if not discard:
            if _git(wt, "status", "--porcelain").stdout.strip():
                raise RuntimeError("dirty worktree")
            repo = str(params.get("repo") or self._repo or lease.get("repo") or "")
            hsha = str(lease.get("session_sha256") or "") or None
            if cb := self._state.find_circuit_breaker(repo=repo, workspace_id=wid):
                raise RuntimeError(f"CIRCUIT_BREAKER: pr={cb.get('pr')}")
            df = str(lease.get("default_branch") or self._default_branch)
            base = _base_ref(root, df)
            head_sha = _git(wt, "rev-parse", "HEAD").stdout.strip()
            cur_branch = _branch(wt)
            require_receipt = bool(params.get("pr_gate_required", True)) and not bool(
                params.get("receipt_verified", False)
            )
            if require_receipt:
                if not _is_ancestor(wt, head_sha, base) or (cur_branch and cur_branch != df):
                    if not self._state.has_valid_receipt(
                        repo=repo,
                        branch=cur_branch or "HEAD",
                        head_sha=head_sha,
                        holder_session_sha256=hsha,
                    ):
                        raise RuntimeError("RECEIPT_MISSING")
                for br in lease.get("lease_branches") or ():
                    if br not in ("", cur_branch, df):
                        proc = _git(root, "rev-parse", "--verify", "--quiet", br, check=False)
                        if proc.returncode == 0:
                            bsha = proc.stdout.strip()
                            if not _is_ancestor(root, bsha, base):
                                if not self._state.has_valid_receipt(
                                    repo=repo,
                                    branch=br,
                                    head_sha=bsha,
                                    holder_session_sha256=hsha,
                                ):
                                    raise RuntimeError(f"RECEIPT_MISSING: {br}")
            _git(root, "worktree", "remove", str(wt))
        else:
            rm = _git(root, "worktree", "remove", "--force", str(wt), check=False)
            if rm.returncode != 0 and wt.exists():
                shutil.rmtree(wt)
        _git(root, "worktree", "prune", check=False)
        self._state.delete_local_lease(wid)
        return {"ok": True, "workspace_id": wid, "released": True}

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

        state_dir_raw = str(ctx_map.get("state_dir") or self._state.state_dir)
        state_dir = str(Path(state_dir_raw).expanduser())
        ld = _norm_lower(Path(state_dir) / "local-leases")
        proj_root = str(ctx_map.get("project_root") or self._configured_root or "").strip()
        if proj_root == "~" or proj_root.startswith("~/"):
            proj_root = str(Path(proj_root).expanduser())
        rd = _norm_lower(proj_root) if proj_root else ""
        cwd_raw = str(ctx_map.get("cwd") or "").strip()
        if cwd_raw == "~" or cwd_raw.startswith("~/"):
            cwd_raw = str(Path(cwd_raw).expanduser())

        def _norm_wt_cand(raw_cand: Any) -> str:
            if not raw_cand:
                return ""
            if isinstance(raw_cand, Path):
                p = raw_cand
            elif isinstance(raw_cand, str) and raw_cand.strip():
                p = Path(raw_cand.strip()).expanduser()
            else:
                return _norm_lower(raw_cand)
            if not p.is_absolute() and not str(raw_cand).strip().startswith("/") and proj_root:
                p = Path(proj_root) / p
            return posixpath.normpath(str(p).replace("\\", "/")).rstrip("/").lower()

        wt_roots: list[str] = []
        for cand in (ctx_map.get("worktrees_dir"), self._worktrees_dir, Path(state_dir) / "worktrees"):
            norm_c = _norm_wt_cand(cand)
            if norm_c and norm_c not in wt_roots:
                wt_roots.append(norm_c)

        def _in_wt(path_lower: str) -> bool:
            return any(path_lower == w or path_lower.startswith(w + "/") for w in wt_roots)

        def _deny(reason: str) -> dict[str, Any]:
            return {
                "decision": {
                    "action": "deny",
                    "reason": reason,
                    "rewritten_command": None,
                    "rewritten_args": None,
                }
            }

        mut = _is_mutating_call(tool_name, tokens, args)
        is_coord = bool(ctx_map.get("is_coordinator"))
        paths = _extract_guard_paths(tokens, args)
        for raw in paths:
            lo = _resolve_guard_path(raw, cwd_raw)
            if (ld and (lo == ld or lo.startswith(ld + "/") or ld in lo)) or "/local-leases/" in lo:
                return _deny("protected: local-leases")
            if mut and rd and (lo == rd or lo.startswith(rd + "/")) and not _in_wt(lo):
                return _deny("read-only project checkout")
            if is_coord and mut and _in_wt(lo):
                return _deny("coordinator barrier")
        if is_coord and mut and not paths and cwd_raw and _in_wt(_norm_lower(cwd_raw)):
            return _deny("coordinator barrier")
        segs = _expand_segs(_collect_command_segs(tokens, args))
        if any(_is_workspace_release_discard(seg) for seg in segs):
            return {
                "decision": {
                    "action": "ask",
                    "reason": "workspace release --discard",
                    "rewritten_command": None,
                    "rewritten_args": None,
                }
            }
        return {"decision": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(LocalWorktreeApp, "delivery-gate local-worktree workspace app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
