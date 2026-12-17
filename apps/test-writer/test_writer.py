"""Test-writer ReviewerPort and StageHook app (api_version: 1)."""

from __future__ import annotations

import re
import sys
from dataclasses import dataclass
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
        for p in (*DEFAULT_ZERO_GLOBS, *cfg.fixture_globs, *cfg.generated_globs)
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
    return SizePolicy(
        test_globs=_globs(size.get("test_globs")),
        generated_globs=_globs(size.get("generated_globs")),
        fixture_globs=_globs(size.get("fixture_globs")),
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


class TestWriterApp(StdioApp):
    name = "test-writer"
    version = "0.3.0"
    provides = ("reviewer", "hooks")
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


def main(argv: list[str] | None = None) -> int:
    return run_cli(TestWriterApp, "delivery-gate test-writer reviewer and hook app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
