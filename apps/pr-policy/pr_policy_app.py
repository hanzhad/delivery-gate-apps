"""Pure stdlib PR Policy ReviewerPort and Hooks app (api_version: 1)."""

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

MERGE_POLICIES = frozenset({"auto", "staging_only", "manual"})
PR_MANUAL_RE = re.compile(r"<!--\s*gate:\s*merge\s*=\s*manual\s*-->", re.IGNORECASE)
ACTIONS: dict[str, dict[str, Any]] = {
    "validate_staging_branch": {
        "read_only": True,
        "mutating": False,
        "description": "Validate staging branch against default_branch and protected_branch_globs.",
    }
}
_DEFAULTS: dict[str, Any] = {
    "merge_policy": "auto",
    "manual_merge_labels": (),
    "honor_body_manual_directive": True,
    "require_owner_labels": (),
    "protected_path_globs": (),
    "protected_branch_globs": (),
    "max_review_rejections": 3,
}
_LIST_KEYS = ("manual_merge_labels", "require_owner_labels", "protected_path_globs", "protected_branch_globs")


def _norm_path(path: str) -> str:
    return re.sub(r"^(?:\./)+", "", path.replace("\\", "/").strip()).lstrip("/")


@lru_cache(maxsize=512)
def _path_re(pat: str) -> re.Pattern[str]:
    tok = {"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
    return re.compile("^" + re.sub(r"\*\*/|\*\*|\*|\?|.", lambda m: tok.get(m.group(0), re.escape(m.group(0))), pat) + "$")


def _match_path_glob(path: str, pattern: str) -> bool:
    norm, pat = _norm_path(path), _norm_path(pattern)
    return bool(_path_re(pat).match(norm if "/" in pat else norm.rsplit("/", 1)[-1]))


@lru_cache(maxsize=256)
def _branch_re(pat: str) -> re.Pattern[str]:
    tok = {"**/": "(?:.+/)?", "/**": "/.+", "**": ".*", "*": "[^/]*", "?": "[^/]"}
    return re.compile("^" + re.sub(r"\*\*/|/\*\*|\*\*|\*|\?|.", lambda m: tok.get(m.group(0), re.escape(m.group(0))), pat) + "$")


def _match_branch_glob(branch: str, pattern: str) -> bool:
    norm = re.sub(r"^(?:\./)+", "", branch.replace("\\", "/"))
    pat = re.sub(r"^(?:\./)+", "", pattern.replace("\\", "/"))
    return bool(_branch_re(pat).match(norm))


def _unwrap(src: Any) -> dict[str, Any]:
    if not isinstance(src, Mapping):
        return {}
    nested = src.get("options")
    out = dict(nested) if isinstance(nested, Mapping) else {}
    for k, v in src.items():
        if k != "options":
            out[k] = v
    return out


def _resolve_opts(base: Mapping[str, Any], *layers: Any) -> dict[str, Any]:
    opts = dict(_DEFAULTS)
    for src in (base, *layers):
        for k, v in _unwrap(src).items():
            if k in _DEFAULTS:
                opts[k] = v
    mp = str(opts["merge_policy"] or "").strip()
    if mp not in MERGE_POLICIES:
        raise ValueError(f"bad merge_policy: {opts['merge_policy']!r}")
    opts["merge_policy"] = mp
    opts["honor_body_manual_directive"] = bool(opts["honor_body_manual_directive"])
    mrr = opts["max_review_rejections"]
    if mrr is not None and (isinstance(mrr, bool) or not isinstance(mrr, int) or mrr < 0):
        raise ValueError("max_review_rejections must be a non-negative integer or null")
    for k in _LIST_KEYS:
        raw = opts[k]
        if isinstance(raw, (str, bytes)) or not isinstance(raw, Sequence):
            raise ValueError(f"{k} must be a list of strings")
        opts[k] = tuple(str(x).strip() for x in raw if isinstance(x, str) and x.strip())
    return opts


class PrPolicyApp(StdioApp):
    name = "pr-policy"
    version = "0.3.0"
    provides = ("reviewer", "hooks")
    run_last = True
    priority = 950
    evaluates_on_findings = True

    def __init__(self) -> None:
        super().__init__()
        self._default_opts: dict[str, Any] = {}
        self._default_branch = "main"
        self.register("reviewer.health", self.health)
        self.register("reviewer.evaluate", self.evaluate)
        self.register("reviewer.format_rollup_bypass_marker", self.format_rollup_bypass_marker)
        self.register("action.describe", self.action_describe)
        self.register("action.run", self.action_run)

    def actions_metadata(self) -> dict[str, dict[str, Any]]:
        return {k: dict(v) for k, v in ACTIONS.items()}

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        self._default_branch = str(self.config.get("default_branch") or "main").strip() or "main"
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}

    def handle_initialize(self, params: dict[str, Any]) -> dict[str, Any]:
        out = super().handle_initialize(params)
        out["priority"] = self.priority
        out["run_last"] = self.run_last
        out["evaluates_on_findings"] = self.evaluates_on_findings
        return out

    def health(self, params: dict[str, Any]) -> dict[str, Any]:
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else params
        opts = _resolve_opts(self._default_opts, ctx.get("options") if isinstance(ctx, Mapping) else None)
        return {
            "pr_policy": {
                "registered": True,
                "enabled": True,
                "merge_policy": opts["merge_policy"],
                "max_review_rejections": opts["max_review_rejections"],
                "protected_path_globs": len(opts["protected_path_globs"]),
            }
        }

    def format_rollup_bypass_marker(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"marker": None}

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        opts = _resolve_opts(self._default_opts, ctx.get("options"))
        h = self.health(ctx)

        raw_fc = ctx.get("finding_commits") or ()
        unique_fc = list(dict.fromkeys(str(c).strip() for c in raw_fc if str(c).strip()))
        max_rej = opts["max_review_rejections"]
        if max_rej is not None and len(unique_fc) > max_rej:
            return {
                "status": "CIRCUIT_BREAKER",
                "reason": f"{len(unique_fc)} finding commits exceeds max_review_rejections={max_rej}",
                "finding_commits": unique_fc,
                "health": h,
                "details": {"finding_rounds": len(unique_fc), "max_review_rejections": max_rej},
            }

        causes: list[tuple[str, str]] = []
        paths = [
            str(f.get("path") or "") if isinstance(f, Mapping) else str(f)
            for f in (pr.get("changed_files") or ())
        ]
        if hit := next((p for g in opts["protected_path_globs"] for p in paths if p and _match_path_glob(p, g)), None):
            causes.append(("protected_paths", f"protected:{hit}"))

        pr_labels = {str(lbl).strip().lower() for lbl in (pr.get("labels") or ()) if str(lbl).strip()}
        rol = {x.lower() for x in opts["require_owner_labels"]}
        if label_hits := sorted(rol & pr_labels):
            causes.append(("no_review_label", ",".join(label_hits)))

        if causes:
            owner_causes = [c for c, _ in causes]
            receipt_eligible = all(c != "no_review_label" for c in owner_causes)
            return {
                "status": "NEEDS_OWNER",
                "reason": ";".join(r for _, r in causes),
                "finding_commits": [],
                "health": h,
                "owner_causes": owner_causes,
                "receipt_eligible": receipt_eligible,
                "details": {"owner_causes": owner_causes, "receipt_eligible": receipt_eligible},
            }

        mp = opts["merge_policy"]
        base_ref = str(pr.get("base_ref") or "").strip()
        default_branch = str(ctx.get("default_branch") or self._default_branch or "main").strip()
        mml = {x.lower() for x in opts["manual_merge_labels"]}
        body = str(pr.get("body") or "")
        manual_hit = bool(mml & pr_labels) or (opts["honor_body_manual_directive"] and bool(PR_MANUAL_RE.search(body)))
        if mp == "manual" or (mp == "staging_only" and base_ref == default_branch) or manual_hit:
            eff_mp = "manual" if manual_hit else mp
            return {
                "status": "READY_NO_MERGE",
                "reason": eff_mp,
                "finding_commits": [],
                "health": h,
                "receipt_eligible": True,
                "details": {"merge_policy": eff_mp, "receipt_eligible": True},
            }

        return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}

    def action_describe(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"actions": self.actions_metadata()}

    def action_run(self, params: dict[str, Any]) -> dict[str, Any]:
        action = str(params.get("action") or "validate_staging_branch").strip()
        if action not in ACTIONS:
            raise ProtoError("UNKNOWN_ACTION", f"unknown action: {action!r}")
        ev = dict(params["event"]) if isinstance(params.get("event"), Mapping) else {}
        args = params.get("arguments") if isinstance(params.get("arguments"), Mapping) else {}
        opts = _resolve_opts(self._default_opts, ev.get("options"), params.get("options"), args)
        branch = str(ev.get("branch") if ev.get("branch") is not None else (params.get("branch") or args.get("branch") or "")).strip()
        default_branch = str(ev.get("base_branch") or params.get("default_branch") or self._default_branch or "main").strip()
        disallowed = not branch or branch == default_branch or any(_match_branch_glob(branch, g) for g in opts["protected_branch_globs"])
        if disallowed:
            reason = f"disallowed '{branch}'" if branch else "empty staging branch"
            return {
                "valid": False,
                "decision": "tighten",
                "reason": reason,
                "verdict": {"exit_code": 3, "status": "FIX_CONTRACT", "allow_admin": False, "reason": reason, "details": {"branch": branch}},
            }
        return {"valid": True, "decision": "continue", "reason": "ok", "verdict": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(PrPolicyApp, "delivery-gate pr-policy reviewer and hook app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
