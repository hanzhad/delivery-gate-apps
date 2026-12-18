"""Test-writer ReviewerPort and StageHook app (api_version: 1)."""

from __future__ import annotations

import hashlib
import json
import os
import re
import secrets
import stat
import sys
from dataclasses import dataclass
from datetime import datetime, timezone
from functools import lru_cache
from pathlib import Path, PurePosixPath
from typing import Any, Literal, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, run_cli  # noqa: E402

Bucket = Literal["zero", "test", "prod"]
ZERO_LOCKFILES = frozenset(
    "package-lock.json npm-shrinkwrap.json yarn.lock pnpm-lock.yaml Cargo.lock "
    "poetry.lock Pipfile.lock uv.lock pdm.lock go.sum Gemfile.lock composer.lock "
    "flake.lock bun.lock bun.lockb mix.lock pubspec.lock Podfile.lock "
    "packages.lock.json gradle.lockfile".split()
)
DEFAULT_ZERO_GLOBS = tuple(
    "docs/** **/*.md **/*.mdx LICENSE* CHANGELOG* **/fixtures/** **/testdata/** "
    "**/__fixtures__/** **/__snapshots__/** **/*.snap **/*.golden".split()
)
DEFAULT_TEST_GLOBS = tuple(
    "**/test/** **/tests/** **/__tests__/** **/__mocks__/** **/spec/** "
    "**/specs/** **/e2e/** test_* test-* *_test.* *.test.* *.spec.* *_spec.*".split()
)
HASH_EXTS = frozenset(".py .sh .bash .zsh .bats .rb .pl .r".split())
SLASH_EXTS = frozenset(
    ".js .jsx .ts .tsx .mjs .cjs .rs .go .java .kt .c .h .cc .cpp .cs "
    ".swift .dart .php .scala .groovy".split()
)
EXECUTABLE_TEST_EXTS = (HASH_EXTS | SLASH_EXTS | {".ex", ".exs", ".lua"}) - {".h"}
ASSERTION_RE = re.compile(
    r"(?:\bassert(?:_[A-Za-z0-9_]+|[A-Z][A-Za-z0-9_]*)?\b|\bexpect\s*\(|"
    r"pytest\.raises\b|\bt\.(?:Fatal|Error)f?\b|\bshould(?:Be|Equal|Have|Match|Throw)\b|"
    r"\.to(?:Be|Equal|Have|Match|Throw)\b)"
)
SKIP_MARKER_RE = re.compile(
    r"(?:#\s*\[\s*ignore\b|\bpytest\.(?:mark\.)?skip(?:if)?\b|\bunittest\.skip(?:If|Unless)?\b|"
    r"\bskipTest\s*\(|\bt\.Skip(?:f|Now)?\b|\b(?:xit|xdescribe|xtest)\b|"
    r"(?:@|\.)skip(?:If|Unless)?\b|\bskip\s*\(|(?:^|[;&|]\s*)skip(?:\s|$))"
)
PY_TOK_RE = re.compile(
    r'(""".*?"""|\'\'\'.*?\'\'\'|""".*$|\'\'\'.*$|#.*$)|'
    r'"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\''
)
HASH_TOK_RE = re.compile(r'"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\'|(#.*)$')
SLASH_TOK_RE = re.compile(
    r'"(?:\\.|[^"\\])*"|`(?:\\.|[^`\\])*`|\'(?:\\.|[^\'\\])*\'|'
    r'(//.*$|/\*.*?\*/|/\*.*$)'
)
RUST_TOK_RE = re.compile(
    r'"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])\'|(//.*$|/\*.*?\*/|/\*.*$)'
)
MIXED_TOK_RE = re.compile(
    r'"(?:\\.|[^"\\])*"|`(?:\\.|[^`\\])*`|\'(?:\\.|[^\'\\])*\'|'
    r'(//.*$|/\*.*?\*/|/\*.*$|#(?!\[).*$)'
)
TEST_WRITER_PREFIX = "[test-writer] "
DEFAULT_NON_PROD_GLOBS = (".github/**",)
MUTATING_FILE_TOOLS = frozenset(
    "slot_edit slot_write slot_put edit write put write_file edit_file write_to_file "
    "replace_file_content multi_replace_file_content delete_file move_file "
    "create_file notebook_edit".split()
)
_PATH_ARG_KEYS = (
    "TargetFile",
    "target_file",
    "AbsolutePath",
    "Path",
    "path",
    "file_path",
    "target_path",
    "destination",
    "dest",
    "source",
    "src",
    "notebook_path",
    "remote_path",
)
_CMD_ARG_KEYS = ("CommandLine", "commandLine", "command", "cmd", "argv")
_SHELL_OPS = frozenset(("&&", "||", ";", "|", "&", "\n"))
_SHELL_BINS = frozenset(("sh", "bash", "dash", "zsh"))
_PWSH_BINS = frozenset(("pwsh", "powershell"))
_GIT_OPT_WITH_VAL = frozenset(
    ("-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--exec-path")
)
_GIT_COMMIT_VAL_FLAGS = frozenset(
    "-F --file -C --reuse-message -c --reedit-message --fixup --squash "
    "--author --date -t --template -u --untracked-files --cleanup "
    "--trailer --pathspec-from-file".split()
)

ACTIONS: dict[str, dict[str, Any]] = {
    "verify": {
        "read_only": True,
        "mutating": False,
        "description": "Validate existing [test-writer] commit and post-test-writer assertions.",
    },
}


@dataclass(frozen=True)
class SizePolicy:
    test_globs: tuple[str, ...] = ()
    generated_globs: tuple[str, ...] = ()
    fixture_globs: tuple[str, ...] = ()
    non_prod_globs: tuple[str, ...] = DEFAULT_NON_PROD_GLOBS


@dataclass(frozen=True)
class ChangedFile:
    path: str
    additions: int = 0
    deletions: int = 0
    added_bytes: int = 0
    status: str = "modified"
    previous_path: str | None = None
    patch: str = ""


@dataclass(frozen=True)
class CommitInfo:
    sha: str
    message: str
    parents: tuple[str, ...] = ()


@dataclass(frozen=True)
class TestWriterValidation:
    valid: bool
    commit_sha: str | None = None
    reason: str = ""
    test_files: tuple[str, ...] = ()
    added_assertions: int = 0


def _split_lines(text: str) -> list[str]:
    return (text[:-1] if text.endswith("\n") else text).split("\n") if text else []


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


def match_glob(path: str, pattern: str) -> bool:
    norm, pat = _norm_path(path), _norm_path(pattern)
    return bool(_glob_re(pat).match(norm if "/" in pat else norm.rsplit("/", 1)[-1]))


def classify_path(path: str, policy: SizePolicy | None = None) -> Bucket:
    cfg, norm = policy or SizePolicy(), _norm_path(path)
    if norm.rsplit("/", 1)[-1] in ZERO_LOCKFILES or any(
        match_glob(norm, p)
        for p in (
            *DEFAULT_ZERO_GLOBS,
            *cfg.fixture_globs,
            *cfg.generated_globs,
            *cfg.non_prod_globs,
        )
    ):
        return "zero"
    return (
        "test"
        if any(match_glob(norm, p) for p in (*DEFAULT_TEST_GLOBS, *cfg.test_globs))
        else "prod"
    )


def _strip_comments(line: str, ext: str, state: list[str | None]) -> str:
    if state[0] is not None:
        close = "*/" if state[0] == "/*" else state[0]
        if (end := line.find(close)) < 0:
            return ""
        state[0], line = None, line[end + len(close) :]
    if ext in SLASH_EXTS and re.match(r"^\s*\*(?:\s|$)", line):
        return ""
    tok_re = (
        PY_TOK_RE
        if ext == ".py"
        else RUST_TOK_RE
        if ext == ".rs"
        else SLASH_TOK_RE
        if ext in SLASH_EXTS
        else HASH_TOK_RE
        if ext in HASH_EXTS
        else MIXED_TOK_RE
    )

    def _repl(m: re.Match[str]) -> str:
        c = m.group(1)
        if c is None:
            return m.group(0)
        if c.startswith("/*") and not c.endswith("*/"):
            state[0] = "/*"
        elif c[:3] in ('"""', "'''") and (len(c) < 6 or not c.endswith(c[:3])):
            state[0] = c[:3]
        return ""

    return tok_re.sub(_repl, line)


def _analyze_patch(patch: str, path: str) -> tuple[int, int, int, bool]:
    ext = PurePosixPath(path).suffix.lower()
    old_st: list[str | None] = [None]
    new_st: list[str | None] = [None]
    old_a, new_a, skips, shebang, in_hunk = 0, 0, 0, False, False
    for line in _split_lines(patch):
        if line.startswith("@@ "):
            in_hunk, old_st[0], new_st[0] = True, None, None
        elif in_hunk and line[:1] in ("+", "-", " "):
            tag, raw = line[0], line[1:]
            if tag != "-":
                shebang = shebang or (tag == "+" and raw.startswith("#!"))
                code = _strip_comments(raw, ext, new_st)
                new_a += bool(ASSERTION_RE.search(code))
                skips += tag == "+" and bool(SKIP_MARKER_RE.search(code))
            if tag != "+":
                old_a += bool(ASSERTION_RE.search(_strip_comments(raw, ext, old_st)))
    return new_a, old_a, skips, shebang


def find_test_writer_commit(commits: Sequence[CommitInfo]) -> CommitInfo | None:
    return next((c for c in commits if c.message.startswith(TEST_WRITER_PREFIX)), None)


def validate_test_writer(
    commits: Sequence[CommitInfo],
    base_to_t_files: Sequence[ChangedFile],
    t_to_head_files: Sequence[ChangedFile] = (),
    policy: SizePolicy | None = None,
) -> TestWriterValidation:
    cfg, commit = policy or SizePolicy(), find_test_writer_commit(commits)
    if commit is None:
        return TestWriterValidation(False, None, "missing [test-writer] commit")

    def fail(msg: str) -> TestWriterValidation:
        return TestWriterValidation(False, commit.sha, msg)

    t_tests, exec_tests, added_asserts = [], 0, 0
    for cf in base_to_t_files:
        path, bucket = _norm_path(cf.path), classify_path(cf.path, cfg)
        if bucket == "prod" or (
            cf.previous_path and classify_path(cf.previous_path, cfg) == "prod"
        ):
            return fail(f"[test-writer] touched prod file '{path}'")
        if bucket == "test":
            new_a, old_a, skips, shebang = _analyze_patch(cf.patch, path)
            if skips:
                return fail(f"[test-writer] added skip marker in '{path}'")
            if cf.status != "removed":
                t_tests.append(path)
                ext = PurePosixPath(path).suffix.lower()
                exec_tests += (
                    ext in EXECUTABLE_TEST_EXTS or (not ext and shebang)
                ) and (cf.additions > 0 or new_a > 0)
            added_asserts += new_a - old_a
    if exec_tests < 1 or added_asserts < 1:
        return fail(
            "[test-writer] must touch >= 1 executable test file"
            if exec_tests < 1
            else "[test-writer] must add >= 1 non-commented assertion"
        )
    t_set = set(t_tests)
    for cf in t_to_head_files:
        path = _norm_path(cf.path)
        prev = _norm_path(cf.previous_path) if cf.previous_path else None
        if (cf.status == "removed" and path in t_set) or (
            cf.status == "renamed" and prev in t_set and classify_path(path, cfg) != "test"
        ):
            verb = "deleted" if cf.status == "removed" else "moved"
            return fail(f"post-[test-writer] {verb} test file '{prev or path}'")
        if path in t_set or prev in t_set:
            new_a, old_a, skips, _ = _analyze_patch(cf.patch, path)
            if skips or new_a < old_a:
                issue = "added skip marker" if skips else "decreased assertions"
                return fail(f"post-[test-writer] {issue} in '{path}'")
    return TestWriterValidation(
        True, commit.sha, "ok", tuple(dict.fromkeys(t_tests)), added_asserts
    )


def _globs(raw: Any) -> tuple[str, ...]:
    if not isinstance(raw, Sequence) or isinstance(raw, (str, bytes)):
        return ()
    return tuple(str(x) for x in raw if isinstance(x, str) and x.strip())


def _size_policy_from_ctx(ctx: Mapping[str, Any]) -> SizePolicy:
    raw_opt = ctx.get("options") if isinstance(ctx.get("options"), Mapping) else {}
    nested = raw_opt.get("options") if isinstance(raw_opt.get("options"), Mapping) else {}
    opt = {**nested, **{k: v for k, v in raw_opt.items() if k != "options"}}
    size = opt.get("size") if isinstance(opt.get("size"), Mapping) else opt
    if not isinstance(size, Mapping):
        return SizePolicy()
    raw_np = size.get("non_prod_globs")
    return SizePolicy(
        test_globs=_globs(size.get("test_globs")),
        generated_globs=_globs(size.get("generated_globs")),
        fixture_globs=_globs(size.get("fixture_globs")),
        non_prod_globs=_globs(raw_np) if raw_np is not None else DEFAULT_NON_PROD_GLOBS,
    )


def _to_commits(raw: Any) -> tuple[CommitInfo, ...]:
    items = raw.get("commits") if isinstance(raw, Mapping) else raw
    if not isinstance(items, Sequence) or isinstance(items, (str, bytes)):
        return ()
    return tuple(
        CommitInfo(
            sha=str(c.get("sha") or ""),
            message=str(c.get("message") or ""),
            parents=tuple(str(p) for p in (c.get("parents") or ())),
        )
        for c in items
        if isinstance(c, Mapping)
    )


def _to_changed_files(raw: Any) -> tuple[ChangedFile, ...]:
    if isinstance(raw, Mapping):
        items = raw.get("files") if raw.get("files") is not None else raw.get("changed_files")
    else:
        items = raw
    if not isinstance(items, Sequence) or isinstance(items, (str, bytes)):
        return ()
    return tuple(
        ChangedFile(
            path=str(f.get("path") or ""),
            additions=int(f.get("additions") or 0),
            deletions=int(f.get("deletions") or 0),
            added_bytes=int(f.get("added_bytes") or 0),
            status=str(f.get("status") or "modified"),
            previous_path=(
                str(f["previous_path"]) if f.get("previous_path") is not None else None
            ),
            patch=str(f.get("patch") or ""),
        )
        for f in items
        if isinstance(f, Mapping)
    )


def _tighten_contract(reason: str, details: Mapping[str, Any]) -> dict[str, Any]:
    return {
        "decision": "tighten",
        "reason": reason,
        "verdict": {
            "exit_code": 3,
            "status": "FIX_CONTRACT",
            "allow_admin": False,
            "reason": reason,
            "details": {"test_writer": dict(details)},
        },
    }


def _guard_allow(reason: str = "") -> dict[str, Any]:
    dec: dict[str, Any] = {"action": "allow"}
    if reason:
        dec["reason"] = reason
    return {"decision": dec}


def _guard_deny(reason: str) -> dict[str, Any]:
    return {"decision": {"action": "deny", "reason": reason}}


def _is_path_link(path: Path) -> bool:
    return path.is_symlink() or bool(getattr(path, "is_junction", lambda: False)())


def _resolve_state_dir(env: Mapping[str, str], ctx: Mapping[str, Any]) -> Path:
    raw_ctx = ctx.get("state_dir")
    if isinstance(raw_ctx, str) and raw_ctx.strip():
        return Path(raw_ctx.strip()).expanduser()
    if env.get("state_dir"):
        return Path(env["state_dir"]).expanduser()
    if os.environ.get("PR_GATE_STATE_DIR"):
        return Path(os.environ["PR_GATE_STATE_DIR"]).expanduser()
    home = env.get("home_dir") or os.environ.get("DELIVERY_GATE_HOME")
    if home:
        return Path(home).expanduser() / "state"
    return Path.home() / ".delivery-gate" / "state"


def _state_file_path(state_dir: Path, workspace_id: str, branch: str) -> Path:
    key = hashlib.sha256(f"{workspace_id}\n{branch}".encode("utf-8")).hexdigest()
    return state_dir / "test_writer_guard" / f"{key}.json"


def _default_guard_state(workspace_id: str, branch: str) -> dict[str, Any]:
    return {
        "workspace_id": workspace_id,
        "branch": branch,
        "has_test_writer_commit": False,
        "confirmed_commit_sha": "",
        "test_writer_session_id": "",
        "updated_at": "",
    }


def _read_guard_state(
    state_dir: Path, path: Path, workspace_id: str, branch: str
) -> dict[str, Any]:
    for p in (state_dir, path.parent, path):
        if _is_path_link(p):
            raise PermissionError(f"symlink disallowed: {p}")
    if not path.is_file():
        return _default_guard_state(workspace_id, branch)
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return _default_guard_state(workspace_id, branch)
    if (
        not isinstance(data, Mapping)
        or data.get("workspace_id") != workspace_id
        or data.get("branch") != branch
    ):
        return _default_guard_state(workspace_id, branch)
    out = _default_guard_state(workspace_id, branch)
    out["has_test_writer_commit"] = bool(data.get("has_test_writer_commit"))
    out["confirmed_commit_sha"] = str(data.get("confirmed_commit_sha") or "")
    out["test_writer_session_id"] = str(data.get("test_writer_session_id") or "")
    out["updated_at"] = str(data.get("updated_at") or "")
    return out


def _write_guard_state(
    state_dir: Path, path: Path, payload: Mapping[str, Any]
) -> None:
    parent = path.parent
    for p in (state_dir, parent, path):
        if _is_path_link(p):
            raise PermissionError(f"symlink disallowed: {p}")
    parent.mkdir(parents=True, exist_ok=True)
    try:
        os.chmod(parent, 0o700)
    except OSError:
        pass
    for p in (parent, path):
        if _is_path_link(p):
            raise PermissionError(f"symlink disallowed: {p}")
    tmp = parent / f".twg-{os.getpid()}-{secrets.token_hex(6)}"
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


def _unwrap_tool_call(tool_name: str, args: Any) -> tuple[str, Any]:
    tn = tool_name.strip().rsplit(":", 1)[-1].rsplit("__", 1)[-1]
    cur_args = args
    if tn == "call_mcp_tool" and isinstance(cur_args, Mapping):
        inner = str(
            cur_args.get("ToolName")
            or cur_args.get("tool_name")
            or cur_args.get("name")
            or ""
        ).strip()
        if inner:
            tn = inner.rsplit(":", 1)[-1].rsplit("__", 1)[-1]
        ra = (
            cur_args.get("Arguments")
            if "Arguments" in cur_args
            else cur_args.get("arguments")
        )
        if isinstance(ra, str):
            try:
                ra = json.loads(ra)
            except ValueError:
                ra = {}
        cur_args = ra
    if tn.startswith("mcp_"):
        for known in sorted((*MUTATING_FILE_TOOLS, "slot_exec", "exec"), key=len, reverse=True):
            if tn.endswith("_" + known):
                tn = known
                break
        else:
            parts = tn.split("_", 2)
            if len(parts) == 3 and parts[2]:
                tn = parts[2]
    return tn, cur_args


def _tokenize_shell(text: str) -> list[tuple[str, bool]]:
    out: list[tuple[str, bool]] = []
    buf: list[str] = []
    q, wp, i, n = False, False, 0, len(text)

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
            op = (
                "&>"
                if ch == "&" and text[i + 1 : i + 2] == ">"
                else (ch * 2 if text[i + 1 : i + 2] == ch else ch)
            )
            out.append((op, False))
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
            while i < len(cur) and (
                cur[i][0].startswith("-")
                or ("=" in cur[i][0] and not cur[i][0].startswith("="))
            ):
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
                elif (
                    tok.startswith("-")
                    and not tok.startswith("--")
                    and "c" in tok[1:]
                    and i + 1 < len(cur)
                ):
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
                i += (
                    2
                    if lo in ("-executionpolicy", "-ep")
                    else (1 if lo.startswith("-") else 0)
                )
                if not lo.startswith("-"):
                    break
            cur = cur[i:]
            continue
        if exe.removesuffix(".exe") == "cmd":
            i = 1
            while i < len(cur) and cur[i][0].startswith("/"):
                if cur[i][0].lower() in ("/c", "/k") and i + 1 < len(cur):
                    inner_text = (
                        cur[i + 1][0]
                        if i + 2 == len(cur)
                        else " ".join(t for t, _ in cur[i + 1 :])
                    )
                    return [], _split_shell_pairs(_tokenize_shell(inner_text))
                i += 1
            cur = cur[i:]
            continue
        break
    return cur, None


def _expand_segs(
    segs: Sequence[Sequence[tuple[str, bool]]], depth: int = 0
) -> list[list[str]]:
    if depth >= 8:
        return [[t for t, _ in s] for s in segs if s]
    out: list[list[str]] = []
    for seg in segs:
        if not seg:
            continue
        cur, inner = _unwrap_seg_pairs(seg)
        if inner is not None:
            out.extend(_expand_segs(inner, depth + 1))
        elif cur:
            out.append([t for t, _ in cur])
    return out


def _collect_cmd_segs(tokens: Sequence[str], args: Any) -> list[list[str]]:
    raw_segs: list[list[tuple[str, bool]]] = []
    toks = [t for t in tokens if isinstance(t, str)]
    if toks:
        raw_segs = _split_shell_pairs([(t, False) for t in toks])
    elif isinstance(args, Mapping):
        for key in _CMD_ARG_KEYS:
            val = args.get(key)
            if isinstance(val, str) and val.strip():
                raw_segs = _split_shell_pairs(_tokenize_shell(val))
                break
            if isinstance(val, Sequence) and not isinstance(val, (str, bytes)) and val:
                raw_segs = _split_shell_pairs(
                    [(str(x), False) for x in val if isinstance(x, str)]
                )
                break
    elif isinstance(args, Sequence) and not isinstance(args, (str, bytes)):
        raw_segs = _split_shell_pairs(
            [(str(x), False) for x in args if isinstance(x, str)]
        )
    return _expand_segs(raw_segs) if raw_segs else []


def _is_test_writer_commit_cmd(seg: Sequence[str]) -> bool:
    if not seg:
        return False
    exe = seg[0].replace("\\", "/").rsplit("/", 1)[-1].lower().removesuffix(".exe")
    if exe != "git":
        return False
    i = 1
    sub = ""
    while i < len(seg):
        tok = seg[i]
        if tok == "--":
            break
        if tok in _GIT_OPT_WITH_VAL and i + 1 < len(seg):
            i += 2
            continue
        if (tok.startswith(("-C", "-c")) and len(tok) > 2) or (
            tok.startswith("--") and "=" in tok
        ):
            i += 1
            continue
        if tok.startswith("-"):
            i += 1
            continue
        sub = tok.lower()
        i += 1
        break
    if sub != "commit":
        return False
    msgs: list[str] = []
    while i < len(seg):
        tok = seg[i]
        if tok == "--":
            break
        if tok in ("-m", "--message") and i + 1 < len(seg):
            msgs.append(seg[i + 1])
            i += 2
            continue
        if tok.startswith("--message="):
            msgs.append(tok.split("=", 1)[1])
            i += 1
            continue
        if tok.startswith("-m") and len(tok) > 2:
            msgs.append(tok[2:])
            i += 1
            continue
        if (
            tok.startswith("-")
            and not tok.startswith("--")
            and tok.endswith("m")
            and len(tok) > 1
            and i + 1 < len(seg)
        ):
            msgs.append(seg[i + 1])
            i += 2
            continue
        if tok in _GIT_COMMIT_VAL_FLAGS and i + 1 < len(seg):
            i += 2
            continue
        i += 1
    return bool(msgs and msgs[0].startswith(TEST_WRITER_PREFIX))


def _extract_file_paths(tokens: Sequence[str], args: Any) -> list[str]:
    if isinstance(args, Mapping):
        out: list[str] = []
        for key in _PATH_ARG_KEYS:
            val = args.get(key)
            if isinstance(val, str) and val.strip():
                out.append(val.strip())
        raw_paths = args.get("paths")
        if isinstance(raw_paths, Sequence) and not isinstance(raw_paths, (str, bytes)):
            for item in raw_paths:
                if isinstance(item, str) and item.strip():
                    out.append(item.strip())
        return out
    return [
        t.strip()
        for t in tokens
        if isinstance(t, str) and t.strip() and not t.strip().startswith("-")
    ]


def _rel_candidate_path(raw: str, ctx: Mapping[str, Any], tool_name: str) -> str:
    raw_s = raw.replace("\\", "/").strip()
    roots: list[str] = []
    raw_wrs = ctx.get("writable_roots")
    if isinstance(raw_wrs, Sequence) and not isinstance(raw_wrs, (str, bytes)):
        roots.extend(str(w) for w in raw_wrs if isinstance(w, str) and w.strip())
    for key in ("project_root", "cwd"):
        val = ctx.get(key)
        if isinstance(val, str) and val.strip():
            roots.append(val)
    norm_roots = sorted(
        {r.replace("\\", "/").strip().rstrip("/") for r in roots if r.strip()},
        key=len,
        reverse=True,
    )
    for root in norm_roots:
        if not root:
            continue
        win_drive = bool(re.match(r"^[A-Za-z]:/", root))
        pfx = root + "/"
        if (raw_s.lower().startswith(pfx.lower()) if win_drive else raw_s.startswith(pfx)):
            raw_s = raw_s[len(pfx) :]
            break
    if tool_name in ("slot_edit", "slot_write", "slot_put", "edit", "write", "put") and not raw_s.startswith("/"):
        pr = str(ctx.get("project_root") or "").replace("\\", "/").strip().rstrip("/")
        repo_dir = pr.rsplit("/", 1)[-1] if pr else ""
        if repo_dir and raw_s.startswith(repo_dir + "/"):
            raw_s = raw_s[len(repo_dir) + 1 :]
    return _norm_path(raw_s)


class TestWriterApp(StdioApp):
    name = "test-writer"
    version = "0.3.0"
    provides = ("reviewer", "hooks", "guard")
    counts_toward_breaker = True

    def __init__(self) -> None:
        super().__init__()
        self._default_opts: dict[str, Any] = {}
        self._default_repo = ""
        self._default_branch = "main"
        self._default_project_root = ""

        self.register("reviewer.health", self.health)
        self.register("reviewer.evaluate", self.evaluate)
        self.register(
            "reviewer.format_rollup_bypass_marker",
            self.format_rollup_bypass_marker,
        )
        self.register("action.describe", self.action_describe)
        self.register("action.run", self.action_run)
        self.register("guard.eval", self.guard_eval)

    def actions_metadata(self) -> dict[str, dict[str, Any]]:
        return {k: dict(v) for k, v in ACTIONS.items()}

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        self._default_repo = str(self.config.get("repo") or "")
        self._default_branch = str(self.config.get("default_branch") or "main")
        self._default_project_root = str(self.config.get("project_root") or "")
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}

    def health(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"test_writer": {"registered": True, "enabled": True}}

    def format_rollup_bypass_marker(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"marker": None}

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx = params.get("context")
        ctx_map = ctx if isinstance(ctx, Mapping) else {}
        h = self.health({})
        if ctx_map.get("is_rollup"):
            return {"status": "CLEAN", "reason": "rollup", "finding_commits": [], "health": h}

        ctx_opts = ctx_map.get("options") if isinstance(ctx_map.get("options"), Mapping) else {}
        merged_opts = {**self._default_opts, **ctx_opts}
        if bool(merged_opts.get("skip_test_writer")):
            return {"status": "CLEAN", "reason": "skipped", "finding_commits": [], "health": h}

        commits = _to_commits(pr.get("commits") or ())
        head_sha = str(ctx_map.get("head_sha") or pr.get("head_sha") or "")
        tw = find_test_writer_commit(commits)
        if tw is None:
            return {
                "status": "FINDINGS",
                "reason": "no [test-writer]",
                "finding_commits": [head_sha] if head_sha else [],
                "health": h,
            }

        repo = str(ctx_map.get("repo") or pr.get("repo") or self._default_repo or "")
        base_sha = str(
            pr.get("base_sha")
            or ctx_map.get("base_sha")
            or (commits[0].parents[0] if commits and commits[0].parents else "")
            or (tw.parents[0] if tw.parents else "")
        )
        if base_sha:
            b2t = _to_changed_files(
                self.call_host(
                    "host.forge_compare",
                    {"repo": repo, "base_oid": base_sha, "head_oid": tw.sha},
                )
            )
        else:
            b2t = _to_changed_files(pr.get("changed_files"))
        t2h: tuple[ChangedFile, ...] = ()
        if head_sha and tw.sha != head_sha:
            t2h = _to_changed_files(
                self.call_host(
                    "host.forge_compare",
                    {"repo": repo, "base_oid": tw.sha, "head_oid": head_sha},
                )
            )
        pol = _size_policy_from_ctx({"options": merged_opts})
        res = validate_test_writer(commits, b2t, t2h, pol)
        if not res.valid:
            return {
                "status": "FINDINGS",
                "reason": res.reason,
                "finding_commits": [head_sha] if head_sha else [],
                "health": h,
            }
        return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}

    def action_describe(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"actions": self.actions_metadata()}

    def action_run(self, params: dict[str, Any]) -> dict[str, Any]:
        action = str(params.get("action") or "verify").strip()
        if action not in ACTIONS:
            raise ProtoError("UNKNOWN_ACTION", f"unknown action: {action!r}")
        raw_ev = params.get("event")
        ev = dict(raw_ev) if isinstance(raw_ev, Mapping) else {}
        ev_opts = ev.get("options") if isinstance(ev.get("options"), Mapping) else {}
        param_opts = params.get("options") if isinstance(params.get("options"), Mapping) else {}
        opts = {**self._default_opts, **ev_opts, **param_opts}

        project_root = str(ev.get("project_root") or self._default_project_root or ".")
        workspace_id = str(ev.get("workspace_id") or "")
        base_branch = str(ev.get("base_branch") or self._default_branch or "main")
        skipped = bool(opts.get("skip_test_writer"))

        pr = ev.get("pr") if isinstance(ev.get("pr"), Mapping) else {}
        if workspace_id:
            commits = _to_commits(
                self.call_host(
                    "host.workspace_commit_log",
                    {
                        "project_root": project_root,
                        "workspace_id": workspace_id,
                        "base_ref": base_branch,
                    },
                )
            )
        else:
            commits = _to_commits(pr.get("commits") or ())

        tw = find_test_writer_commit(commits)
        if tw is not None and not skipped:
            if workspace_id:
                base_oid = (
                    (commits[0].parents[0] if commits and commits[0].parents else "")
                    or (tw.parents[0] if tw.parents else "")
                    or base_branch
                )
                b2t = _to_changed_files(
                    self.call_host(
                        "host.workspace_compare",
                        {
                            "project_root": project_root,
                            "workspace_id": workspace_id,
                            "base_oid": base_oid,
                            "head_oid": tw.sha,
                        },
                    )
                )
                head_oid = commits[-1].sha if commits else tw.sha
                t2h: tuple[ChangedFile, ...] = ()
                if tw.sha != head_oid:
                    t2h = _to_changed_files(
                        self.call_host(
                            "host.workspace_compare",
                            {
                                "project_root": project_root,
                                "workspace_id": workspace_id,
                                "base_oid": tw.sha,
                                "head_oid": head_oid,
                            },
                        )
                    )
            else:
                repo = str(ev.get("repo") or pr.get("repo") or self._default_repo or "")
                base_oid = str(
                    pr.get("base_sha")
                    or (commits[0].parents[0] if commits and commits[0].parents else "")
                    or (tw.parents[0] if tw.parents else "")
                )
                if base_oid:
                    b2t = _to_changed_files(
                        self.call_host(
                            "host.forge_compare",
                            {"repo": repo, "base_oid": base_oid, "head_oid": tw.sha},
                        )
                    )
                else:
                    b2t = _to_changed_files(pr.get("changed_files"))
                head_oid = str(
                    pr.get("head_sha")
                    or ev.get("head_sha")
                    or (commits[-1].sha if commits else tw.sha)
                )
                t2h = ()
                if head_oid and tw.sha != head_oid:
                    t2h = _to_changed_files(
                        self.call_host(
                            "host.forge_compare",
                            {"repo": repo, "base_oid": tw.sha, "head_oid": head_oid},
                        )
                    )

            pol = _size_policy_from_ctx({"gates": ev.get("gates"), "options": opts})
            res = validate_test_writer(commits, b2t, t2h, pol)
            details = {
                "valid": res.valid,
                "commit_sha": res.commit_sha,
                "reason": res.reason,
                "test_files": list(res.test_files),
                "added_assertions": res.added_assertions,
            }
            if not res.valid:
                return _tighten_contract(res.reason, details)
            return {
                "decision": "continue",
                "reason": "ok",
                "verdict": None,
                "test_writer": details,
            }

        if opts.get("require_commit") and not skipped:
            msg = "missing [test-writer] commit"
            return _tighten_contract(msg, {"valid": False, "reason": msg})
        return {
            "decision": "continue",
            "reason": "skipped" if skipped else "no [test-writer] commit",
            "verdict": None,
        }

    def guard_eval(self, params: dict[str, Any]) -> dict[str, Any]:
        ctx = params.get("context")
        ctx_map = ctx if isinstance(ctx, Mapping) else {}
        param_opts = (
            params.get("options") if isinstance(params.get("options"), Mapping) else {}
        )
        ctx_opts = (
            ctx_map.get("options") if isinstance(ctx_map.get("options"), Mapping) else {}
        )
        opts = {**self._default_opts, **ctx_opts, **param_opts}
        if opts.get("skip_test_writer") is True:
            return _guard_allow("test-writer skipped via option")

        raw_tool = str(params.get("tool_name") or "")
        tool_name, args = _unwrap_tool_call(raw_tool, params.get("args"))
        raw_tokens = params.get("tokens")
        tokens = (
            [str(t) for t in raw_tokens]
            if isinstance(raw_tokens, Sequence) and not isinstance(raw_tokens, (str, bytes))
            else []
        )

        workspace_id = str(ctx_map.get("workspace_id") or "")
        branch = str(ctx_map.get("branch") or "")
        session_id = str(ctx_map.get("session_id") or "")
        state_dir = _resolve_state_dir(self.env, ctx_map)
        state_path = _state_file_path(state_dir, workspace_id, branch)

        if any(_is_test_writer_commit_cmd(seg) for seg in _collect_cmd_segs(tokens, args)):
            if session_id:
                state = _read_guard_state(state_dir, state_path, workspace_id, branch)
                state["test_writer_session_id"] = session_id
                state["updated_at"] = datetime.now(timezone.utc).isoformat()
                _write_guard_state(state_dir, state_path, state)
            return _guard_allow("recorded test-writer session")

        if tool_name not in MUTATING_FILE_TOOLS:
            return _guard_allow()

        paths = _extract_file_paths(tokens, args)
        if not paths:
            return _guard_allow()

        pol = _size_policy_from_ctx({"options": opts})
        prod_paths = [
            rel
            for p in paths
            if classify_path(rel := _rel_candidate_path(p, ctx_map, tool_name), pol) == "prod"
        ]
        if not prod_paths:
            return _guard_allow("non-prod path")

        state = _read_guard_state(state_dir, state_path, workspace_id, branch)
        if state.get("has_test_writer_commit") is not True:
            base_ref = str(opts.get("default_branch") or self._default_branch or "main")
            cb_params: dict[str, Any] = {"base_ref": base_ref}
            if ctx_map.get("project_root"):
                cb_params["project_root"] = str(ctx_map["project_root"])
            if workspace_id:
                cb_params["workspace_id"] = workspace_id
            try:
                raw_log = self.call_host("host.workspace_commit_log", cb_params)
            except ProtoError as err:
                return _guard_deny(
                    f"Production edit blocked: unable to verify '[test-writer] ' commit ({err.message})."
                )
            tw = find_test_writer_commit(_to_commits(raw_log))
            if tw is not None:
                state["has_test_writer_commit"] = True
                state["confirmed_commit_sha"] = tw.sha
                state["updated_at"] = datetime.now(timezone.utc).isoformat()
                _write_guard_state(state_dir, state_path, state)

        if state.get("has_test_writer_commit") is not True:
            return _guard_deny(
                "Production edit blocked: create a '[test-writer] ' commit before editing production files."
            )

        tw_session = str(state.get("test_writer_session_id") or "")
        if tw_session and session_id == tw_session:
            return _guard_deny(
                "Same-session violation: test-writer session cannot modify production files; use a separate implementation session."
            )
        return _guard_allow("ok")


def main(argv: list[str] | None = None) -> int:
    return run_cli(TestWriterApp, "delivery-gate test-writer reviewer and hook app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
