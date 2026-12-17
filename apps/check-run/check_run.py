"""Pure stdlib CheckRun ReviewerPort app (api_version: 1)."""

from __future__ import annotations

import re
import sys
from pathlib import Path
from typing import Any, Mapping

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

_FAIL = frozenset({"failure", "failed", "timed_out", "action_required", "cancelled", "startup_failure", "stale"})
_DONE = frozenset({"completed", "complete"})
_LINT_RE = re.compile(r"\blint(?:er|ing)?\b", re.I)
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
    if st not in _DONE or not conc or conc == "pending":
        return "pending"
    if conc in ("skipped", "neutral"):
        return "skipped"
    return "success"


def _step_state(step: Mapping[str, Any]) -> str:
    return _state({
        "status": step.get("status") or ("completed" if step.get("conclusion") else "in_progress"),
        "conclusion": step.get("conclusion"),
    })


def _eval_states(states: list[str], label: str, empty_reason: str) -> tuple[str, str, str] | None:
    if "failed" in states:
        return "FINDINGS", "FIX_CI", f"{label} fail"
    if "pending" in states:
        return "WAIT", "WAIT_CI", f"{label} wait"
    if "success" in states:
        return None
    return "FINDINGS", "FIX_CI", empty_reason


class CheckRunApp(StdioApp):
    name = "check-run"
    version = "0.3.0"
    provides = ("reviewer",)
    priority = 20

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

    def handle_initialize(self, params: dict[str, Any]) -> dict[str, Any]:
        out = super().handle_initialize(params)
        out["priority"] = self.priority
        return out

    def health(self, params: dict[str, Any]) -> dict[str, Any]:
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else params
        ctx_map = ctx if isinstance(ctx, Mapping) else {}
        opts = _merge_opts(self._default_opts, ctx_map, self.name)
        gates = ctx_map.get("gates") if isinstance(ctx_map.get("gates"), Mapping) else {}
        raw_names_opt = opts.get("names")
        if isinstance(raw_names_opt, str):
            raw_names_list = [raw_names_opt]
        elif isinstance(raw_names_opt, (list, tuple)):
            raw_names_list = list(raw_names_opt)
        else:
            raw_names_list = []
        raw_names = [*raw_names_list, opts.get("name")]
        names = list(dict.fromkeys(str(n).strip() for n in raw_names if n and str(n).strip()))
        return {
            "check_run": {
                "registered": True,
                "enabled": True,
                "require_ci": bool(opts.get("require_ci", False)),
                "require_lint": bool(opts.get("require_lint", False)),
                "names": names,
                "allow_commit_status": bool(opts.get("allow_commit_status", gates.get("allow_commit_status", False))),
            }
        }

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        opts = _merge_opts(self._default_opts, ctx, self.name)
        gates = ctx.get("gates") if isinstance(ctx.get("gates"), Mapping) else {}
        allow_status = bool(opts.get("allow_commit_status", gates.get("allow_commit_status", False)))
        h = self.health(ctx)
        checks = [
            c for c in (pr.get("checks") or ())
            if isinstance(c, Mapping) and (allow_status or not c.get("is_commit_status", False))
        ]
        require_ci = bool(opts.get("require_ci", False))
        require_lint = bool(opts.get("require_lint", False))
        lint_check = str(opts.get("lint_check") or "").strip()

        def _verdict(status: str, vstatus: str, reason: str) -> dict[str, Any]:
            return {"status": status, "verdict_status": vstatus, "reason": reason, "finding_commits": [], "health": h}

        if require_ci:
            if res := _eval_states([_state(c) for c in checks], "CI", "ci: no successful check"):
                return _verdict(*res)

        if require_lint:
            tgt = lint_check.lower() if lint_check else None
            hit = (lambda n: _lw(n) == tgt) if tgt else (lambda n: bool(_LINT_RE.search(str(n or ""))))
            lint_states = [_state(c) for c in checks if hit(c.get("name"))] + [
                _step_state(s) for c in checks for s in (c.get("steps") or ()) if isinstance(s, Mapping) and hit(s.get("name"))
            ]
            if res := _eval_states(lint_states, "lint", "lint: no matching check"):
                return _verdict(*res)

        raw_names = [*(opts.get("names") or ()), opts.get("name"), *(() if require_lint else (lint_check,))]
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
                    return _verdict("FINDINGS", "FIX_CI", f"failed:{req}")
                elif any(_state(c) == "pending" for c in hits):
                    waiting.append(req)
            if waiting:
                return _verdict("WAIT", "WAIT_CI", f"wait:{','.join(waiting)}")
            return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}

        if not require_ci and not require_lint:
            if not checks:
                return _verdict("WAIT", "WAIT_CI", "wait:no checks")
            failed = [str(c.get("name") or "check") for c in checks if _state(c) == "failed"]
            if failed:
                return _verdict("FINDINGS", "FIX_CI", f"failed:{','.join(failed)}")
            pending = [str(c.get("name") or "check") for c in checks if _state(c) == "pending"]
            if pending:
                return _verdict("WAIT", "WAIT_CI", f"wait:{','.join(pending)}")

        return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}

    def format_rollup_bypass_marker(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"marker": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(CheckRunApp, "delivery-gate check-run reviewer app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
