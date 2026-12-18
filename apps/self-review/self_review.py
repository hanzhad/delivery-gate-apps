"""Read-only self-review hook app (api_version: 1)."""

from __future__ import annotations

import ast
import io
import re
import subprocess
import sys
import textwrap
import tokenize
from functools import lru_cache
from pathlib import Path, PurePosixPath
from typing import Any, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, run_cli  # noqa: E402

_DBG_RE = re.compile(
    r"(?:\bbreakpoint\s*\(|\bi?pdb\.set_trace\b|\bconsole\.(?:log|debug)\s*\(|\bdebugger\s*;)"
)
_EMPTY_ASSERT_RE = re.compile(
    r"(?:^\s*assert\s+(?:True|1\s*==\s*1|0\s*==\s*0)\s*$|\bself\.assertTrue\(\s*True\s*\))"
)
_SLASH_EXTS = frozenset(
    ".js .jsx .ts .tsx .mjs .cjs .rs .go .java .kt .c .h .cc .cpp .cs .swift .dart .php .scala .groovy".split()
)
_SLASH_TOK_RE = re.compile(
    r'"(?:\\.|[^"\\])*"|`(?:\\.|[^`\\])*`|\'(?:\\.|[^\'\\])*\'|(//.*$|/\*.*?\*/|/\*.*$)'
)
_MIXED_TOK_RE = re.compile(
    r'(""".*?"""|\'\'\'.*?\'\'\'|""".*$|\'\'\'.*$|(?://|#)[^\n]*|/\*.*?\*/|/\*.*$)|'
    r'"(?:\\.|[^"\\])*"|`(?:\\.|[^`\\])*`|\'(?:\\.|[^\'\\])*\''
)
_HUNK_RE = re.compile(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")
_GIT_HDR_RE = re.compile(r'^diff --git (?:"([^"]+)"|(a/.+?)) (?:"([^"]+)"|(b/.+))$')

ACTIONS: dict[str, dict[str, Any]] = {
    "run": {
        "read_only": True,
        "mutating": False,
        "description": "Scan unified diff hunks for debug leftovers, empty assertions, and changed-file limits.",
    }
}


def _split_lines(text: str) -> list[str]:
    return (text[:-1] if text.endswith("\n") else text).split("\n") if text else []


def _norm_path(path: str) -> str:
    return re.sub(r"^(?:\./)+", "", path.replace("\\", "/").strip()).lstrip("/")


def _unquote_git_path(raw: str, strip_ab: bool = True) -> str:
    text = raw.strip().split("\t", 1)[0]
    if len(text) >= 2 and text[0] == '"' and text[-1] == '"':
        esc = {b"n": b"\n", b"r": b"\r", b"t": b"\t", b"\\": b"\\", b'"': b'"'}
        text = re.sub(
            rb'\\([0-7]{3}|[nrt"\\])',
            lambda m: bytes([int(m.group(1), 8)])
            if m.group(1)[:1].isdigit()
            else esc[m.group(1)],
            text[1:-1].encode("utf-8"),
        ).decode("utf-8", errors="replace")
    return text[2:] if strip_ab and text.startswith(("a/", "b/")) else text


def parse_unified_diff(diff_text: str) -> list[tuple[str, str]]:
    """Return list of (path, patch_text) tuples."""
    files: list[tuple[str, str]] = []
    cur: dict[str, Any] | None = None
    in_hunk = False
    old_rem = 0
    new_rem = 0

    def push(ho: str = "", hn: str = "") -> dict[str, Any]:
        nonlocal cur, in_hunk, old_rem, new_rem
        if cur and (path := cur["new"] or cur["old"] or cur["hn"] or cur["ho"]):
            files.append((_norm_path(path), "\n".join(cur["lines"])))
        in_hunk, old_rem, new_rem = False, 0, 0
        cur = {"ho": ho, "hn": hn, "old": "", "new": "", "lines": []}
        return cur

    for line in _split_lines(diff_text):
        if line.startswith("diff --git "):
            m = _GIT_HDR_RE.match(line)
            push(
                _unquote_git_path(m.group(1) or m.group(2)) if m else "",
                _unquote_git_path(m.group(3) or m.group(4)) if m else "",
            )["lines"].append(line)
        elif line.startswith("@@ ") and cur is not None:
            hm = _HUNK_RE.match(line)
            old_rem = int(hm.group(2)) if hm and hm.group(2) is not None else 1
            new_rem = int(hm.group(4)) if hm and hm.group(4) is not None else 1
            in_hunk = True
            cur["lines"].append(line)
        elif in_hunk and cur is not None:
            cur["lines"].append(line)
            if line.startswith("+"):
                new_rem -= 1
            elif line.startswith("-"):
                old_rem -= 1
            elif line.startswith(" ") or line == "":
                old_rem -= 1
                new_rem -= 1
            in_hunk = old_rem > 0 or new_rem > 0
        elif line.startswith("--- "):
            rec = (
                push()
                if (cur is None or any(l.startswith(("@@ ", "--- ")) for l in cur["lines"]))
                else cur
            )
            raw = line[4:].strip()
            rec["old"] = "" if raw.startswith("/dev/null") else _unquote_git_path(raw)
            rec["lines"].append(line)
        elif cur is not None:
            cur["lines"].append(line)
            if line.startswith("+++ "):
                raw = line[4:].strip()
                if not raw.startswith("/dev/null"):
                    cur["new"] = _unquote_git_path(raw)
            elif line.startswith(("rename to ", "copy to ")):
                cur["new"] = _unquote_git_path(line.split(" ", 2)[2], False)
    push()
    return files


def _git_diff(project_root: str, explicit_ref: str | None, base_branch: str) -> str:
    root = project_root or "."
    if explicit_ref:
        candidates = [explicit_ref]
    else:
        candidates = [f"origin/{base_branch}", base_branch, "HEAD"]
    target = candidates[-1]
    for cand in candidates:
        chk = subprocess.run(
            ["git", "-C", root, "rev-parse", "--verify", "--quiet", cand],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            check=False,
        )
        if chk.returncode == 0:
            target = cand
            break
    proc = subprocess.run(
        ["git", "-C", root, "diff", "-M", target],
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )
    if proc.returncode != 0:
        raise RuntimeError(proc.stderr.strip() or proc.stdout.strip() or "git diff failed")
    return proc.stdout


_PY_EXTS = frozenset((".py", ".pyi"))
_VALID_RULES = frozenset(("debug_leftover", "empty_assertion", "max_files"))
_SKIP_PY_TOKS = frozenset(
    tok
    for name in ("COMMENT", "STRING", "FSTRING_START", "FSTRING_MIDDLE", "FSTRING_END")
    if (tok := getattr(tokenize, name, None)) is not None
)


@lru_cache(maxsize=256)
def _glob_re(pat: str) -> re.Pattern[str]:
    tok = {"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
    return re.compile("^" + re.sub(r"\*\*/|\*\*|\*|\?|.", lambda m: tok.get(m.group(0), re.escape(m.group(0))), pat) + "$")


def _match_glob(path: str, pattern: str) -> bool:
    norm, pat = _norm_path(path), _norm_path(pattern)
    return bool(_glob_re(pat).match(norm if "/" in pat else norm.rsplit("/", 1)[-1]))


def _parse_str_list(raw: Any, name: str) -> tuple[str, ...]:
    if raw is None:
        return ()
    if isinstance(raw, (str, bytes)) or not isinstance(raw, Sequence):
        raise ValueError(f"{name} must be a list of strings")
    items: list[str] = []
    for entry in raw:
        if not isinstance(entry, str) or not entry.strip():
            raise ValueError(f"{name} entries must be non-empty strings")
        items.append(entry.strip())
    return tuple(items)


def _strip_comments_and_strings(line: str, ext: str, state: list[str | None]) -> str:
    if state[0] is not None:
        close = "*/" if state[0] == "/*" else state[0]
        if (end := line.find(close)) < 0:
            return ""
        state[0], line = None, line[end + len(close) :]
    if ext in _SLASH_EXTS and re.match(r"^\s*\*(?:\s|$)", line):
        return ""
    tok_re = _SLASH_TOK_RE if ext in _SLASH_EXTS else _MIXED_TOK_RE

    def _repl(m: re.Match[str]) -> str:
        c = m.group(1)
        if c is None:
            return " "
        if c.startswith("/*") and not c.endswith("*/"):
            state[0] = "/*"
        elif c[:3] in ('"""', "'''") and (len(c) < 6 or not c.endswith(c[:3])):
            state[0] = c[:3]
        return " "

    return tok_re.sub(_repl, line)


def _scan_text_lines(
    path: str, lines: Sequence[str], ext: str, disabled: frozenset[str]
) -> list[str]:
    out: list[str] = []
    state: list[str | None] = [None]
    for line in lines:
        cleaned = _strip_comments_and_strings(line, ext, state)
        if "debug_leftover" not in disabled and _DBG_RE.search(cleaned):
            out.append(f"{path}: debug leftover")
        elif "empty_assertion" not in disabled and _EMPTY_ASSERT_RE.search(cleaned):
            out.append(f"{path}: empty assertion")
    return out


def _scan_python_hunk(path: str, added_lines: Sequence[str], disabled: frozenset[str]) -> list[str]:
    if not added_lines:
        return []
    py_lines = ["" if ln.lstrip().startswith("//") else ln for ln in added_lines]
    src = textwrap.dedent("\n".join(py_lines))
    try:
        tree = ast.parse(src)
    except SyntaxError:
        tree = None
    if tree is not None:
        hits: list[tuple[int, str]] = []
        seen_dbg: set[int] = set()
        seen_assert: set[int] = set()
        for node in ast.walk(tree):
            lineno = getattr(node, "lineno", 0)
            if "debug_leftover" not in disabled:
                if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "breakpoint":
                    if lineno not in seen_dbg:
                        seen_dbg.add(lineno)
                        hits.append((lineno, f"{path}: debug leftover"))
                elif (
                    isinstance(node, ast.Attribute)
                    and node.attr == "set_trace"
                    and isinstance(node.value, ast.Name)
                    and node.value.id in ("pdb", "ipdb")
                ):
                    if lineno not in seen_dbg:
                        seen_dbg.add(lineno)
                        hits.append((lineno, f"{path}: debug leftover"))
            if "empty_assertion" not in disabled:
                if isinstance(node, ast.Assert):
                    is_empty = (
                        (isinstance(node.test, ast.Constant) and node.test.value is True)
                        or (
                            isinstance(node.test, ast.Compare)
                            and len(node.test.ops) == 1
                            and isinstance(node.test.ops[0], ast.Eq)
                            and len(node.test.comparators) == 1
                            and isinstance(node.test.left, ast.Constant)
                            and isinstance(node.test.comparators[0], ast.Constant)
                            and node.test.left.value == node.test.comparators[0].value
                            and node.test.left.value in (0, 1)
                        )
                    )
                    if is_empty and lineno not in seen_assert:
                        seen_assert.add(lineno)
                        hits.append((lineno, f"{path}: empty assertion"))
                elif (
                    isinstance(node, ast.Call)
                    and isinstance(node.func, ast.Attribute)
                    and node.func.attr == "assertTrue"
                    and isinstance(node.func.value, ast.Name)
                    and node.func.value.id == "self"
                    and len(node.args) >= 1
                    and isinstance(node.args[0], ast.Constant)
                    and node.args[0].value is True
                ):
                    if lineno not in seen_assert:
                        seen_assert.add(lineno)
                        hits.append((lineno, f"{path}: empty assertion"))
        hits.sort(key=lambda item: item[0])
        return [msg for _, msg in hits]

    # Partial Python hunk fallback: tokenize to exclude STRING/COMMENT tokens
    line_bufs: dict[int, list[str]] = {}
    last_ok = 0
    try:
        for tok in tokenize.generate_tokens(io.StringIO("\n".join(py_lines) + "\n").readline):
            last_ok = max(last_ok, tok.end[0])
            if tok.type in _SKIP_PY_TOKS or tok.type in (
                tokenize.NL, tokenize.NEWLINE, tokenize.INDENT, tokenize.DEDENT, tokenize.ENDMARKER,
            ):
                continue
            line_bufs.setdefault(tok.start[0], []).append(tok.string)
    except (tokenize.TokenError, IndentationError):
        pass
    out: list[str] = []
    for idx in range(1, len(py_lines) + 1):
        if idx <= last_ok:
            code = " ".join(line_bufs.get(idx, ()))
            if "debug_leftover" not in disabled and _DBG_RE.search(code):
                out.append(f"{path}: debug leftover")
            elif "empty_assertion" not in disabled and _EMPTY_ASSERT_RE.search(code):
                out.append(f"{path}: empty assertion")
        else:
            out.extend(_scan_text_lines(path, [py_lines[idx - 1]], ".py", disabled))
    return out


def _scan_patch(path: str, patch: str, disabled: frozenset[str]) -> list[str]:
    ext = PurePosixPath(path).suffix.lower()
    hunks: list[list[str]] = []
    cur: list[str] = []
    for line in patch.splitlines():
        if line.startswith("@@ "):
            if cur:
                hunks.append(cur)
                cur = []
            continue
        if line.startswith("+") and not line.startswith("+++"):
            cur.append(line[1:])
    if cur:
        hunks.append(cur)
    findings: list[str] = []
    for added in hunks:
        if ext in _PY_EXTS:
            findings.extend(_scan_python_hunk(path, added, disabled))
        else:
            findings.extend(_scan_text_lines(path, added, ext, disabled))
    return findings


class SelfReviewApp(StdioApp):
    name = "self-review"
    version = "0.3.0"
    provides = ("hooks",)

    def __init__(self) -> None:
        super().__init__()
        self._default_opts: dict[str, Any] = {}
        self.register("action.describe", self.action_describe)
        self.register("action.run", self.action_run)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}

    def actions_metadata(self) -> dict[str, dict[str, Any]]:
        return {k: dict(v) for k, v in ACTIONS.items()}

    def action_describe(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"actions": self.actions_metadata()}

    def action_run(self, params: dict[str, Any]) -> dict[str, Any]:
        action = str(params.get("action") or "run").strip()
        if action not in ACTIONS:
            raise ProtoError("UNKNOWN_ACTION", f"unknown action: {action!r}")
        raw_event = params.get("event")
        event = dict(raw_event) if isinstance(raw_event, Mapping) else {}
        ev_opts = event.get("options") if isinstance(event.get("options"), Mapping) else {}
        param_opts = params.get("options") if isinstance(params.get("options"), Mapping) else {}
        opts = {**self._default_opts, **ev_opts, **param_opts}
        base_branch = str(
            event.get("base_branch") or self.config.get("default_branch") or "main"
        )
        explicit_ref = str(opts["diff_ref"]) if opts.get("diff_ref") else None
        req_clean = bool(opts.get("require_clean", True))
        max_files = None if opts.get("max_files") is None else int(opts["max_files"])
        ignore_paths = _parse_str_list(opts.get("ignore_paths"), "ignore_paths")
        raw_disabled = _parse_str_list(opts.get("disabled_rules"), "disabled_rules")
        unknown_rules = sorted(set(raw_disabled) - _VALID_RULES)
        if unknown_rules:
            raise ValueError(f"unknown disabled_rules: {', '.join(unknown_rules)}")
        disabled_rules = frozenset(raw_disabled)

        raw_diff = params.get("diff_text")
        if raw_diff is None:
            pr = event.get("pr") if isinstance(event.get("pr"), Mapping) else None
            changed = pr.get("changed_files") if pr is not None else None
            if isinstance(changed, Sequence) and not isinstance(changed, (str, bytes)):
                files = [
                    (_norm_path(str(cf.get("path") or "")), str(cf.get("patch") or ""))
                    for cf in changed
                    if isinstance(cf, Mapping)
                ]
            else:
                proj_root = str(
                    event.get("project_root") or self.config.get("project_root") or "."
                )
                diff_text = _git_diff(proj_root, explicit_ref, base_branch)
                files = parse_unified_diff(diff_text)
        else:
            files = parse_unified_diff(str(raw_diff))

        findings: list[str] = []
        if "max_files" not in disabled_rules and max_files is not None and len(files) > max_files:
            findings.append(f"changed files {len(files)} exceeds max_files={max_files}")
        for path, patch in files:
            if any(_match_glob(path, pat) for pat in ignore_paths):
                continue
            findings.extend(_scan_patch(path, patch, disabled_rules))
        reason = "; ".join(findings[:5])
        if findings and req_clean:
            return {
                "decision": "tighten",
                "reason": reason,
                "verdict": {
                    "exit_code": 3,
                    "status": "FIX_FINDINGS",
                    "allow_admin": False,
                    "reason": reason,
                    "details": {"self_review_findings": findings},
                },
            }
        return {
            "decision": "continue",
            "reason": reason or "clean",
            "verdict": None,
            "findings": findings,
        }


def main(argv: list[str] | None = None) -> int:
    return run_cli(SelfReviewApp, "delivery-gate self-review hook app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
