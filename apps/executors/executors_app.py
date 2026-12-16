"""Pure stdlib Executors ReviewerPort and Hooks app (api_version: 1)."""

from __future__ import annotations

import re
import sys
from pathlib import Path
from typing import Any, Mapping

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, run_cli  # noqa: E402

EXEC_RE = re.compile(r"<!--\s*EXECUTORS:START\s*-->(.+?)<!--\s*EXECUTORS:END\s*-->", re.DOTALL)
ACTIONS: dict[str, dict[str, Any]] = {
    "validate": {"read_only": True, "mutating": False, "description": "Require a non-empty EXECUTORS block."}
}
_has_executors = lambda body: bool((m := EXEC_RE.search(body)) and m.group(1).strip())


class ExecutorsApp(StdioApp):
    name = "executors"
    version = "0.1.0"
    provides = ("reviewer", "hooks")

    def __init__(self) -> None:
        super().__init__()
        self._default_opts: dict[str, Any] = {}
        self.register("reviewer.health", self.health)
        self.register("reviewer.evaluate", self.evaluate)
        self.register("reviewer.format_rollup_bypass_marker", self.format_rollup_bypass_marker)
        self.register("action.describe", self.action_describe)
        self.register("action.run", self.action_run)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}

    def actions_metadata(self) -> dict[str, dict[str, Any]]:
        return {k: dict(v) for k, v in ACTIONS.items()}

    def health(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"executors": {"registered": True, "enabled": True}}

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        opts = {**self._default_opts, **(ctx.get("options") if isinstance(ctx.get("options"), Mapping) else {})}
        h = self.health(ctx)
        if ctx.get("docs_only") or opts.get("docs_only") or _has_executors(str(pr.get("body") or "")):
            return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}
        return {"status": "FINDINGS", "reason": "no EXECUTORS", "finding_commits": [], "health": h}

    def format_rollup_bypass_marker(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"marker": None}

    def action_describe(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"actions": self.actions_metadata()}

    def action_run(self, params: dict[str, Any]) -> dict[str, Any]:
        action = str(params.get("action") or "validate").strip()
        if action not in ACTIONS:
            raise ProtoError("UNKNOWN_ACTION", f"unknown action: {action!r}")
        event = dict(params["event"]) if isinstance(params.get("event"), Mapping) else {}
        opts = {**self._default_opts, **(event.get("options") if isinstance(event.get("options"), Mapping) else {})}
        pr = event.get("pr")
        if isinstance(pr, Mapping) and not opts.get("docs_only") and not _has_executors(str(pr.get("body") or "")):
            return {
                "decision": "tighten",
                "reason": "no EXECUTORS",
                "verdict": {"exit_code": 3, "status": "FIX_CONTRACT", "allow_admin": False, "reason": "no EXECUTORS", "details": {}},
            }
        return {"decision": "continue", "reason": "ok", "verdict": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(ExecutorsApp, "delivery-gate executors reviewer and hook app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
