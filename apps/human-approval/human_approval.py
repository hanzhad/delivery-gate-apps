"""Pure stdlib HumanApproval ReviewerPort app (api_version: 1)."""

from __future__ import annotations

import sys
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Mapping

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

_lw = lambda v: str(v or "").strip().lower()


def _ts_key(raw: Any) -> tuple[int, float]:
    s = str(raw or "").strip()
    if not s:
        return (0, 0.0)
    try:
        dt = datetime.fromisoformat(s[:-1] + "+00:00" if s.endswith(("Z", "z")) else s)
        return (1, (dt if dt.tzinfo else dt.replace(tzinfo=timezone.utc)).timestamp())
    except ValueError:
        return (0, 0.0)


def _sha_match(oid: str, head: str) -> bool:
    if not oid or not head:
        return False
    return oid == head or (len(oid) >= 7 and len(head) >= 7 and (head.startswith(oid) or oid.startswith(head)))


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


class HumanApprovalApp(StdioApp):
    name = "human-approval"
    version = "0.3.0"
    provides = ("reviewer",)
    run_last = True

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
        return {"human_approval": {"registered": True, "enabled": True}}

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        opts = _merge_opts(self._default_opts, ctx, self.name)
        h = self.health(ctx)
        head, pr_author = _lw(ctx.get("head_sha") or pr.get("head_sha")), _lw(pr.get("author"))
        ignore_bots = bool(opts.get("ignore_bots", True))
        min_approvals = max(1, int(opts.get("min_approvals", 1)))
        excl_logins = {_lw(x) for x in (opts.get("exclude_logins") or ()) if _lw(x)}
        raw_mk = opts.get("exclude_body_markers")
        markers = ((raw_mk,) if raw_mk else ()) if isinstance(raw_mk, str) else tuple(str(m) for m in (raw_mk or ()) if m)

        latest: dict[str, str] = {}
        finding_commits: set[str] = set()
        for rv in sorted((r for r in (pr.get("reviews") or ()) if isinstance(r, Mapping)), key=lambda r: _ts_key(r.get("submitted_at"))):
            login, state, body, oid = _lw(rv.get("author")), str(rv.get("state") or "").strip().upper(), str(rv.get("body") or ""), _lw(rv.get("commit_oid"))
            if not login or (ignore_bots and (bool(rv.get("is_bot", False)) or login.endswith("[bot]"))) or (pr_author and login == pr_author) or login in excl_logins or any(m in body for m in markers):
                continue
            if state == "CHANGES_REQUESTED":
                if sha := (oid or head):
                    finding_commits.add(sha)
                latest[login] = "CHANGES_REQUESTED"
            elif state == "APPROVED" and _sha_match(oid, head):
                latest[login] = "APPROVED"
            elif state == "DISMISSED":
                latest.pop(login, None)

        fcs = sorted(finding_commits)
        if "CHANGES_REQUESTED" in latest.values():
            return {"status": "FINDINGS", "reason": "changes requested", "finding_commits": fcs, "health": h}
        approvals = sum(1 for st in latest.values() if st == "APPROVED")
        if approvals >= min_approvals:
            return {"status": "CLEAN", "reason": f"{approvals} approved", "finding_commits": fcs, "health": h}
        return {"status": "NEEDS_OWNER", "reason": "human approval required", "finding_commits": fcs, "health": h}

    def format_rollup_bypass_marker(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"marker": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(HumanApprovalApp, "delivery-gate human-approval reviewer app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
