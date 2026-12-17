"""Read-only self-review hook app (api_version: 1)."""

from __future__ import annotations

import re
import subprocess
import sys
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


def _strip_comments(line: str, ext: str, state: list[str | None]) -> str:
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
            return m.group(0)
        if c.startswith("/*") and not c.endswith("*/"):
            state[0] = "/*"
        elif c[:3] in ('"""', "'''") and (len(c) < 6 or not c.endswith(c[:3])):
            state[0] = c[:3]
        return ""

    return tok_re.sub(_repl, line)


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
        if max_files is not None and len(files) > max_files:
            findings.append(f"changed files {len(files)} exceeds max_files={max_files}")
        for path, patch in files:
            ext = PurePosixPath(path).suffix.lower()
            comment_state: list[str | None] = [None]
            for line in patch.splitlines():
                if line.startswith("@@ "):
                    comment_state[0] = None
                    continue
                if line.startswith("+") and not line.startswith("+++"):
                    added = _strip_comments(line[1:], ext, comment_state)
                    if _DBG_RE.search(added):
                        findings.append(f"{path}: debug leftover")
                    elif _EMPTY_ASSERT_RE.search(added):
                        findings.append(f"{path}: empty assertion")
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
