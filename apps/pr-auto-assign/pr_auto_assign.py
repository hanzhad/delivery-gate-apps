#!/usr/bin/env python3
"""JSON-over-stdio hook app that assigns pull request assignees via host.forge_assign (api_version: 1)."""

from __future__ import annotations

import sys
from pathlib import Path
from typing import Any, Mapping

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, blocked_infra_verdict, run_cli  # noqa: E402

ACTIONS: dict[str, dict[str, Any]] = {
    "assign": {
        "read_only": False,
        "mutating": True,
        "description": "Assign configured pull request assignees.",
    }
}


class PrAutoAssignApp(StdioApp):
    """api_version=1 stdio hook app for assigning pull request assignees."""

    name: str = "pr-auto-assign"
    version: str = "0.3.0"
    provides: tuple[str, ...] = ("hooks",)

    def __init__(self) -> None:
        super().__init__()
        self._default_opts: dict[str, Any] = {}
        self.register("action.describe", self.action_describe)
        self.register("action.run", self.action_run)

    def actions_metadata(self) -> dict[str, dict[str, Any]]:
        return {k: dict(v) for k, v in ACTIONS.items()}

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}

    def action_describe(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"actions": self.actions_metadata()}

    def action_run(self, params: dict[str, Any]) -> dict[str, Any]:
        action = str(params.get("action") or "").strip()
        if action not in ACTIONS:
            raise ProtoError("UNKNOWN_ACTION", f"unknown action: {action!r}")

        raw_event = params.get("event")
        event = dict(raw_event) if isinstance(raw_event, Mapping) else {}
        ev_opts = event.get("options") if isinstance(event.get("options"), Mapping) else {}
        param_opts = params.get("options") if isinstance(params.get("options"), Mapping) else {}
        options = {**self._default_opts, **ev_opts, **param_opts}

        repo = str(event.get("repo") or self.config.get("repo") or "").strip()
        pr_number = event.get("pr_number")
        read_only = bool(event.get("read_only", False))
        raw_assignees = options.get("assignees")
        assignees = (
            [
                str(item).strip()
                for item in raw_assignees
                if item is not None and not isinstance(item, bool) and str(item).strip()
            ]
            if isinstance(raw_assignees, (list, tuple))
            else []
        )

        if (
            read_only
            or not assignees
            or not repo
            or pr_number is None
            or isinstance(pr_number, bool)
            or not str(pr_number).strip()
        ):
            return {"decision": "continue", "reason": "skipped", "verdict": None}

        pr_text = str(pr_number).strip()
        pr_arg: int | str = int(pr_text) if pr_text.isdigit() else pr_text
        try:
            self.call_host(
                "host.forge_assign",
                {"repo": repo, "pr_number": pr_arg, "assignees": assignees},
            )
        except ProtoError as exc:
            msg = str(exc.message).strip() or "host.forge_assign failed"
            return blocked_infra_verdict(msg)

        return {"decision": "continue", "reason": "assigned", "verdict": None}


def main(argv: list[str] | None = None) -> int:
    return run_cli(PrAutoAssignApp, "delivery-gate pr-auto-assign hook app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
