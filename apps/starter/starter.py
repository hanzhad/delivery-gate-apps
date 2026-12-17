"""Neutral reference app for the delivery-gate api_version=1 stdio protocol."""

from __future__ import annotations

import sys
from pathlib import Path
from typing import Any, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, run_cli  # noqa: E402

ACTIONS: dict[str, dict[str, Any]] = {
    "echo": {
        "read_only": True,
        "mutating": False,
        "description": "Echo hook stage and event metadata without modifying files.",
    },
    "check": {
        "read_only": True,
        "mutating": False,
        "description": "Scan added diff lines for configured forbidden substrings.",
    },
}


class StarterApp(StdioApp):
    name = "starter"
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
        action = str(params.get("action") or "").strip()
        if action not in ACTIONS:
            raise ProtoError("UNKNOWN_ACTION", f"unknown action: {action!r}")
        raw_event = params.get("event")
        event = dict(raw_event) if isinstance(raw_event, Mapping) else {}
        ev_opts = event.get("options") if isinstance(event.get("options"), Mapping) else {}
        param_opts = params.get("options") if isinstance(params.get("options"), Mapping) else {}
        opts = {**self._default_opts, **ev_opts, **param_opts}
        if action == "echo":
            stage = str(event.get("stage") or "")
            when = str(event.get("when") or "")
            return {
                "decision": "continue",
                "reason": f"starter:echo stage={stage} when={when}".strip(),
                "verdict": None,
                "echo": {
                    "stage": stage,
                    "when": when,
                    "repo": str(event.get("repo") or ""),
                    "options": dict(opts),
                },
            }
        diff_text = params.get("diff_text")
        if diff_text is None:
            pr = event.get("pr") if isinstance(event.get("pr"), Mapping) else {}
            changed = pr.get("changed_files")
            if isinstance(changed, Sequence) and not isinstance(changed, (str, bytes)):
                text = "\n".join(
                    str(cf.get("patch") or "")
                    for cf in changed
                    if isinstance(cf, Mapping) and cf.get("patch")
                )
            else:
                text = ""
        else:
            text = str(diff_text)
        forbidden = [
            str(s) for s in (opts.get("forbidden_substrings") or []) if str(s)
        ]
        require_clean = bool(opts.get("require_clean", False))
        findings: list[str] = []
        for idx, line in enumerate(text.splitlines(), 1):
            if line.startswith("+") and not line.startswith("+++"):
                content = line[1:]
                for token in forbidden:
                    if token in content:
                        findings.append(f"line {idx}: matched {token!r}")
        reason = "; ".join(findings[:5]) if findings else "clean"
        if findings and require_clean:
            return {
                "decision": "tighten",
                "reason": reason,
                "verdict": {
                    "exit_code": 3,
                    "status": "FIX_FINDINGS",
                    "allow_admin": False,
                    "reason": reason,
                    "details": {"starter_findings": findings},
                },
            }
        return {
            "decision": "continue",
            "reason": reason,
            "verdict": None,
            "findings": findings,
        }


def main(argv: list[str] | None = None) -> int:
    return run_cli(StarterApp, "delivery-gate starter reference app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
