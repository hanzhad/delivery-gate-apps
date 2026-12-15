"""Pure stdlib git-worktree WorkspacePort and guard app (api_version: 1)."""

from __future__ import annotations

import hashlib
import json
import os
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

_BLK = (".git", ".handbook", ".delivery-gate")
_BP = re.compile(r"^(?://wsl(?:\.localhost|\$)|/mnt/[a-zA-Z]/)", re.I)
_SAFE_SLUG = re.compile(r"[^A-Za-z0-9._-]+")
_SHA40_RE = re.compile(r"^[0-9a-fA-F]{40}$")
_MUTATING_TOOLS = frozenset(
    "write_file edit_file write_to_file replace_file_content multi_replace_file_content "
    "delete_file move_file create_file notebook_edit".split()
)
_MUTATING_CMDS = frozenset(
    "rm mv cp tee chmod chown ln touch mkdir rmdir truncate dd install patch mktemp".split()
)
_REDIR_OPS = frozenset((">", ">>", ">|", "&>", "1>", "2>", "1>>", "2>>"))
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


def _extract_guard_paths(tokens: Sequence[str], args: Any) -> list[str]:
    paths: list[str] = []
    for tok in tokens[1:]:
        if isinstance(tok, str) and tok and not tok.startswith("-"):
            paths.append(tok)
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
    elif isinstance(args, Sequence) and not isinstance(args, (str, bytes)):
        for item in args:
            if isinstance(item, str) and item.strip() and not item.startswith("-"):
                paths.append(item)
    return paths


def _is_mutating_call(tool_name: str, tokens: Sequence[str], args: Any) -> bool:
    tn = tool_name.strip().rsplit(":", 1)[-1].rsplit("__", 1)[-1]
    if tn in _MUTATING_TOOLS:
        return True
    for tok in tokens:
        if not isinstance(tok, str):
            continue
        cmd = tok.replace("\\", "/").rsplit("/", 1)[-1].lower()
        if cmd in _MUTATING_CMDS or tok in _REDIR_OPS:
            return True
    if isinstance(args, Sequence) and not isinstance(args, (str, bytes)):
        for tok in args:
            if isinstance(tok, str) and (
                tok.replace("\\", "/").rsplit("/", 1)[-1].lower() in _MUTATING_CMDS
                or tok in _REDIR_OPS
            ):
                return True
    return False


class LocalWorktreeApp(StdioApp):
    name = "local-worktree"
    version = "0.1.0"
    provides = ("workspace", "guard")

    def __init__(self) -> None:
        super().__init__()
        self._state = _LocalState(_default_state_dir({}))
        self._worktrees_dir: Path | None = None
        self._default_branch = "main"
        self._repo = ""
        self._configured_root = ""

        self.register("workspace.resolve_project_root", self.resolve_project_root)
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

    def acquire(self, params: dict[str, Any]) -> dict[str, Any]:
        root = self._resolve_root(str(params["project_root"]))
        holder = str(params["holder"])
        session_id = params.get("session_id")
        wid = f"wt-{secrets.token_hex(4)}"
        repo_key = self._repo or str(params.get("repo") or "") or root.name
        if self._worktrees_dir is not None:
            wt = self._worktrees_dir / _slug(repo_key) / wid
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

        state_dir = str(ctx_map.get("state_dir") or self._state.state_dir)
        ld = _norm_lower(Path(state_dir) / "local-leases")
        proj_root = str(ctx_map.get("project_root") or self._configured_root or "").strip()
        rd = _norm_lower(proj_root) if proj_root else ""
        wt_base = self._worktrees_dir or (Path(state_dir) / "worktrees")
        wd = _norm_lower(wt_base)

        mut = _is_mutating_call(tool_name, tokens, args)
        for raw in _extract_guard_paths(tokens, args):
            lo = raw.replace("\\", "/").lower()
            if (ld and ld in lo) or "/local-leases/" in lo:
                return {
                    "decision": {
                        "action": "deny",
                        "reason": "protected: local-leases",
                        "rewritten_command": None,
                        "rewritten_args": None,
                    }
                }
            if mut and rd and (lo == rd or lo.startswith(rd + "/")) and not lo.startswith(wd + "/"):
                return {
                    "decision": {
                        "action": "deny",
                        "reason": "read-only project checkout",
                        "rewritten_command": None,
                        "rewritten_args": None,
                    }
                }
        return {"decision": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(LocalWorktreeApp, "delivery-gate local-worktree workspace app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
