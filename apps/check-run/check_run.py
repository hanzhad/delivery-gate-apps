"""Pure stdlib CheckRun ReviewerPort app (api_version: 1)."""

from __future__ import annotations

import sys
from pathlib import Path
from typing import Any, Mapping

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

_FAIL = frozenset({"failure", "failed", "timed_out", "action_required", "cancelled", "startup_failure", "stale"})
_DONE = frozenset({"completed", "complete"})
_lw = lambda v: str(v or "").strip().lower()


def _unwrap(src: Any) -> dict[str, Any]:
    if not isinstance(src, Mapping):
        return {}
    nested = src.get("options")
    out = dict(nested) if isinstance(nested, Mapping) else {}
    for k, v in src.items():
        if k != "options":
            out[k] = v
    return out


def _merge_opts(base: Mapping[str, Any], ctx: Mapping[str, Any], kind: str) -> dict[str, Any]:
    opts = _unwrap(base)
    opts.update(_unwrap(ctx.get("options")))
    for rev in (ctx.get("gates") or {}).get("reviewers") or ():
        if isinstance(rev, Mapping) and str(rev.get("kind") or "") == kind:
            for k, v in _unwrap(rev).items():
                if k != "kind":
                    opts.setdefault(k, v)
    return opts


def _state(chk: Mapping[str, Any]) -> str:
    st, conc = _lw(chk.get("status")), _lw(chk.get("conclusion"))
    if conc in _FAIL:
        return "failed"
    return "pending" if (st not in _DONE or not conc or conc == "pending") else "ok"


class CheckRunApp(StdioApp):
    name = "check-run"
    version = "0.1.0"
    provides = ("reviewer",)

    def __init__(self) -> None:
        super().__init__()
        self._default_opts: dict[str, Any] = {}
        self.register("reviewer.health", self.health)
        self.register("reviewer.evaluate", self.evaluate)
        self.register("reviewer.format_rollup_bypass_marker", self.format_rollup_bypass_marker)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}

    def health(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"check_run": {"registered": True, "enabled": True}}

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        opts = _merge_opts(self._default_opts, ctx, self.name)
        gates = ctx.get("gates") if isinstance(ctx.get("gates"), Mapping) else {}
        allow_status = bool(gates.get("allow_commit_status", opts.get("allow_commit_status", False)))
        h = self.health(ctx)
        checks = [
            c for c in (pr.get("checks") or ())
            if isinstance(c, Mapping) and (allow_status or not c.get("is_commit_status", False))
        ]
        lint_check = str(opts.get("lint_check") or "").strip()
        raw_names = [*(opts.get("names") or ()), opts.get("name"), lint_check]
        req_names = list(dict.fromkeys(str(n).strip() for n in raw_names if n and str(n).strip()))
        if req_names:
            waiting: list[str] = []
            for req in req_names:
                tgt = req.lower()
                hits = [c for c in checks if _lw(c.get("name")) == tgt] or [
                    {"status": s.get("status") or ("completed" if s.get("conclusion") else "in_progress"), "conclusion": s.get("conclusion")}
                    for c in checks for s in (c.get("steps") or ()) if isinstance(s, Mapping) and _lw(s.get("name")) == tgt
                ]
                if not hits:
                    waiting.append(req)
                elif any(_state(c) == "failed" for c in hits):
                    return {"status": "FINDINGS", "reason": f"failed:{req}", "finding_commits": [], "health": h}
                elif any(_state(c) == "pending" for c in hits):
                    waiting.append(req)
            if waiting:
                return {"status": "WAIT", "reason": f"wait:{','.join(waiting)}", "finding_commits": [], "health": h}
            return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}
        failed = [str(c.get("name") or "check") for c in checks if _state(c) == "failed"]
        if failed:
            return {"status": "FINDINGS", "reason": f"failed:{','.join(failed)}", "finding_commits": [], "health": h}
        pending = [str(c.get("name") or "check") for c in checks if _state(c) == "pending"]
        if pending:
            return {"status": "WAIT", "reason": f"wait:{','.join(pending)}", "finding_commits": [], "health": h}
        return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}

    def format_rollup_bypass_marker(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"marker": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(CheckRunApp, "delivery-gate check-run reviewer app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
