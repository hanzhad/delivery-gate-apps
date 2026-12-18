"""Pure stdlib DiffBudget ReviewerPort and Hooks app (api_version: 1)."""

from __future__ import annotations

import re
import sys
from functools import lru_cache
from pathlib import Path
from typing import Any, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, run_cli  # noqa: E402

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
DEFAULTS: dict[str, Any] = {
    "max_prod_lines": 600,
    "max_prod_bytes": 49152,
    "max_test_lines": 1500,
    "max_test_bytes": 122880,
    "max_zero_bucket_bytes": 2097152,
    "test_globs": (),
    "generated_globs": (),
    "fixture_globs": (),
    "skip_on_rollup": True,
}
_INT_KEYS = ("max_prod_lines", "max_prod_bytes", "max_test_lines", "max_test_bytes", "max_zero_bucket_bytes")
_GLOB_KEYS = ("test_globs", "generated_globs", "fixture_globs")
_HUNK_RE = re.compile(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")
_GIT_HDR_RE = re.compile(r'^diff --git (?:"([^"]+)"|(a/.+?)) (?:"([^"]+)"|(b/.+))$')
ACTIONS: dict[str, dict[str, Any]] = {
    "check": {"read_only": True, "mutating": False, "description": "Evaluate unified diff_text against diff budget limits."}
}


def _split_lines(text: str) -> list[str]:
    return (text[:-1] if text.endswith("\n") else text).split("\n") if text else []


def _norm_path(path: str) -> str:
    return re.sub(r"^(?:\./)+", "", path.replace("\\", "/").strip()).lstrip("/")


@lru_cache(maxsize=512)
def _glob_re(pat: str) -> re.Pattern[str]:
    tok = {"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
    return re.compile("^" + re.sub(r"\*\*/|\*\*|\*|\?|.", lambda m: tok.get(m.group(0), re.escape(m.group(0))), pat) + "$")


def match_glob(path: str, pattern: str) -> bool:
    norm, pat = _norm_path(path), _norm_path(pattern)
    return bool(_glob_re(pat).match(norm if "/" in pat else norm.rsplit("/", 1)[-1]))


def _unquote_git_path(raw: str, strip_ab: bool = True) -> str:
    text = raw.strip().split("\t", 1)[0]
    if len(text) >= 2 and text[0] == '"' and text[-1] == '"':
        esc = {b"n": b"\n", b"r": b"\r", b"t": b"\t", b"\\": b"\\", b'"': b'"'}
        text = re.sub(rb'\\([0-7]{3}|[nrt"\\])', lambda m: bytes([int(m.group(1), 8)]) if m.group(1)[:1].isdigit() else esc[m.group(1)], text[1:-1].encode("utf-8")).decode("utf-8", errors="replace")
    return text[2:] if strip_ab and text.startswith(("a/", "b/")) else text


def parse_unified_diff(diff_text: str) -> list[dict[str, Any]]:
    files: list[dict[str, Any]] = []
    cur: dict[str, Any] | None = None
    in_hunk, old_rem, new_rem = False, 0, 0

    def push(ho: str = "", hn: str = "") -> dict[str, Any]:
        nonlocal cur, in_hunk, old_rem, new_rem
        if cur and (path := cur["new"] or cur["old"] or cur["hn"] or cur["ho"]):
            files.append({"path": _norm_path(path), "additions": cur["add"], "deletions": cur["del"], "added_bytes": cur["bytes"], "patch": "\n".join(cur["lines"])})
        in_hunk, old_rem, new_rem = False, 0, 0
        cur = {"ho": ho, "hn": hn, "old": "", "new": "", "add": 0, "del": 0, "bytes": 0, "lines": []}
        return cur

    for line in _split_lines(diff_text):
        if line.startswith("diff --git "):
            m = _GIT_HDR_RE.match(line)
            push(_unquote_git_path(m.group(1) or m.group(2)) if m else "", _unquote_git_path(m.group(3) or m.group(4)) if m else "")["lines"].append(line)
        elif line.startswith("@@ ") and cur is not None:
            hm = _HUNK_RE.match(line)
            old_rem, new_rem, in_hunk = (int(hm.group(2)) if hm and hm.group(2) is not None else 1), (int(hm.group(4)) if hm and hm.group(4) is not None else 1), True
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
                if not raw.startswith("/dev/null"):
                    cur["new"] = _unquote_git_path(raw)
            elif line.startswith(("rename to ", "copy to ")):
                cur["new"] = _unquote_git_path(line.split(" ", 2)[2], False)
    push()
    return files


def _unwrap(src: Any) -> dict[str, Any]:
    if not isinstance(src, Mapping):
        return {}
    nested = src.get("options")
    out = dict(nested) if isinstance(nested, Mapping) else {}
    for k, v in src.items():
        if k != "options":
            out[k] = v
    return out


def _resolve_policy(base: Mapping[str, Any], *layers: Any) -> dict[str, Any]:
    opts = dict(DEFAULTS)
    for src in (base, *layers):
        for k, v in _unwrap(src).items():
            if k in _INT_KEYS or k in _GLOB_KEYS or k == "skip_on_rollup":
                opts[k] = v
    for k in _INT_KEYS:
        val = opts[k]
        if isinstance(val, bool) or not isinstance(val, int) or val < 0:
            raise ValueError(f"{k} must be a non-negative integer")
    for k in _GLOB_KEYS:
        raw = opts[k]
        if isinstance(raw, (str, bytes)) or not isinstance(raw, Sequence):
            raise ValueError(f"{k} must be a list of strings")
        items: list[str] = []
        for g in raw:
            if not isinstance(g, str) or not g.strip():
                raise ValueError(f"{k} entries must be non-empty strings")
            items.append(g)
        opts[k] = tuple(items)
    opts["skip_on_rollup"] = bool(opts.get("skip_on_rollup", True))
    return opts


def classify_path(path: str, policy: Mapping[str, Any]) -> str:
    norm = _norm_path(path)
    if norm.rsplit("/", 1)[-1] in ZERO_LOCKFILES or any(match_glob(norm, p) for p in (*DEFAULT_ZERO_GLOBS, *policy["fixture_globs"], *policy["generated_globs"])):
        return "zero"
    return "test" if any(match_glob(norm, p) for p in (*DEFAULT_TEST_GLOBS, *policy["test_globs"])) else "prod"


def evaluate_budget(files: Sequence[Mapping[str, Any]], policy: Mapping[str, Any]) -> dict[str, Any]:
    totals = {"zero": [0, 0], "test": [0, 0], "prod": [0, 0]}
    entries: list[dict[str, Any]] = []
    for cf in files:
        if not isinstance(cf, Mapping):
            continue
        path = _norm_path(str(cf.get("path") or ""))
        bucket = classify_path(path, policy)
        add_l, add_b = max(0, int(cf.get("additions") or 0)), max(0, int(cf.get("added_bytes") or 0))
        patch = str(cf.get("patch") or "")
        if add_b == 0 and add_l > 0 and "@@ " in patch:
            add_b = sum(len(ln[1:].encode("utf-8")) for ln in _split_lines(("\n" + patch).split("\n@@ ", 1)[1]) if ln.startswith("+"))
        totals[bucket][0] += add_l
        totals[bucket][1] += add_b
        if add_l > 0 or add_b > 0:
            entries.append({"path": path, "bucket": bucket, "additions": add_l, "deletions": max(0, int(cf.get("deletions") or 0)), "added_bytes": add_b})
    exceeded = (
        "prod" if totals["prod"][0] > policy["max_prod_lines"] or totals["prod"][1] > policy["max_prod_bytes"]
        else "test" if totals["test"][0] > policy["max_test_lines"] or totals["test"][1] > policy["max_test_bytes"]
        else "zero" if totals["zero"][1] > policy["max_zero_bucket_bytes"]
        else None
    )
    entries.sort(key=lambda e: (0 if e["bucket"] == exceeded else 1, -e["added_bytes"] if exceeded == "zero" else -e["additions"], -e["added_bytes"], e["path"]))
    buckets = {b: {"lines": totals[b][0], "bytes": totals[b][1]} for b in ("zero", "test", "prod")}
    return {
        "zero_lines": totals["zero"][0], "zero_bytes": totals["zero"][1],
        "test_lines": totals["test"][0], "test_bytes": totals["test"][1],
        "prod_lines": totals["prod"][0], "prod_bytes": totals["prod"][1],
        "exceeded_bucket": exceeded,
        "buckets": buckets,
        "top_files": entries[:10],
    }


class DiffBudgetApp(StdioApp):
    name = "diff-budget"
    version = "0.3.0"
    provides = ("reviewer", "hooks")
    capabilities = ("diff_check",)
    priority = 10

    def __init__(self) -> None:
        super().__init__()
        self._default_opts: dict[str, Any] = {}
        self.register("reviewer.health", self.health)
        self.register("reviewer.evaluate", self.evaluate)
        self.register("reviewer.format_rollup_bypass_marker", self.format_rollup_bypass_marker)
        self.register("action.describe", self.action_describe)
        self.register("action.run", self.action_run)

    def actions_metadata(self) -> dict[str, dict[str, Any]]:
        return {k: dict(v) for k, v in ACTIONS.items()}

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}

    def handle_initialize(self, params: dict[str, Any]) -> dict[str, Any]:
        out = super().handle_initialize(params)
        out["priority"] = self.priority
        return out

    def health(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"diff_budget": {"registered": True, "enabled": True}}

    def format_rollup_bypass_marker(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"marker": None}

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        policy = _resolve_policy(self._default_opts, ctx.get("options"))
        h = self.health(ctx)
        if ctx.get("is_rollup") and policy["skip_on_rollup"]:
            return {"status": "CLEAN", "reason": "rollup", "finding_commits": [], "health": h}
        summary = evaluate_budget(pr.get("changed_files") or (), policy)
        exceeded = summary["exceeded_bucket"]
        details = {"exceeded_bucket": exceeded, "buckets": summary["buckets"], "top_files": summary["top_files"], "diff_budget": summary}
        if exceeded:
            return {"status": "REFUSED_SIZE", "reason": f"bucket '{exceeded}' exceeded limit", "finding_commits": [], "health": h, "details": details}
        reason = f"prod={summary['prod_lines']}L/{summary['prod_bytes']}B test={summary['test_lines']}L/{summary['test_bytes']}B zero={summary['zero_bytes']}B"
        return {"status": "CLEAN", "reason": reason, "finding_commits": [], "health": h, "details": details}

    def action_describe(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"actions": self.actions_metadata()}

    def action_run(self, params: dict[str, Any]) -> dict[str, Any]:
        action = str(params.get("action") or "check").strip()
        if action not in ACTIONS:
            raise ProtoError("UNKNOWN_ACTION", f"unknown action: {action!r}")
        ev = dict(params["event"]) if isinstance(params.get("event"), Mapping) else {}
        args = params.get("arguments") if isinstance(params.get("arguments"), Mapping) else {}
        policy = _resolve_policy(self._default_opts, ev.get("options"), params.get("options"), args)
        raw_diff = params.get("diff_text")
        if raw_diff is None:
            raw_diff = args.get("diff_text") if "diff_text" in args else ev.get("diff_text")
        if raw_diff is None and ev.get("is_rollup") and policy["skip_on_rollup"]:
            summary = evaluate_budget((), policy)
            return {
                "ok": True, "exit_code": 0, "status": "OK",
                "decision": "continue", "reason": "rollup",
                "exceeded_bucket": None, "buckets": summary["buckets"], "top_files": summary["top_files"], "diff_budget": summary,
                "verdict": None,
            }
        if raw_diff is None:
            pr = ev.get("pr") if isinstance(ev.get("pr"), Mapping) else {}
            changed = pr.get("changed_files")
            files = changed if isinstance(changed, Sequence) and not isinstance(changed, (str, bytes)) else ()
        else:
            files = parse_unified_diff(str(raw_diff))
        summary = evaluate_budget(files, policy)
        exceeded = summary["exceeded_bucket"]
        if exceeded:
            reason = f"bucket '{exceeded}' exceeded limit"
            details = {"exceeded_bucket": exceeded, "buckets": summary["buckets"], "top_files": summary["top_files"], "diff_budget": summary}
            return {
                "ok": False, "exit_code": 5, "status": "PR_TOO_LARGE",
                "decision": "tighten", "reason": reason,
                "exceeded_bucket": exceeded, "buckets": summary["buckets"], "top_files": summary["top_files"], "diff_budget": summary,
                "verdict": {"exit_code": 5, "status": "PR_TOO_LARGE", "allow_admin": False, "reason": reason, "details": details},
            }
        reason = f"prod={summary['prod_lines']}L/{summary['prod_bytes']}B test={summary['test_lines']}L/{summary['test_bytes']}B zero={summary['zero_bytes']}B"
        return {
            "ok": True, "exit_code": 0, "status": "OK",
            "decision": "continue", "reason": reason,
            "exceeded_bucket": None, "buckets": summary["buckets"], "top_files": summary["top_files"], "diff_budget": summary,
            "verdict": None,
        }


def main(argv: list[str] | None = None) -> int:
    return run_cli(DiffBudgetApp, "delivery-gate diff-budget reviewer and hook app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
