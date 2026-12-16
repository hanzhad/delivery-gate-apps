#!/usr/bin/env python3
"""Standalone JSON-over-stdio hook app that assigns pull request assignees (api_version: 1)."""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from typing import Any, Callable, Mapping, TextIO

API_VERSION = 1
APP_NAME = "pr-auto-assign"
APP_VERSION = "0.1.0"

ACTIONS: dict[str, dict[str, Any]] = {
    "assign": {
        "read_only": False,
        "mutating": True,
        "description": "Assign configured pull request assignees.",
    }
}


def _ok(req_id: Any, result: Any) -> dict[str, Any]:
    return {
        "api_version": API_VERSION,
        "id": req_id,
        "ok": True,
        "result": result if result is not None else {},
    }


def _err(req_id: Any, code: str, message: str) -> dict[str, Any]:
    return {
        "api_version": API_VERSION,
        "id": req_id,
        "ok": False,
        "error": {"code": str(code), "message": str(message)},
    }


def _default_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        cmd,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )


def _tighten_infra(reason: str) -> dict[str, Any]:
    return {
        "decision": "tighten",
        "reason": reason,
        "verdict": {
            "exit_code": 7,
            "status": "BLOCKED_INFRA",
            "allow_admin": False,
            "reason": reason,
            "details": {},
        },
    }


class PrAutoAssignApp:
    """Standalone api_version=1 stdio app for assigning pull request assignees."""

    name: str = APP_NAME
    version: str = APP_VERSION
    provides: tuple[str, ...] = ("hooks",)

    def __init__(
        self,
        *,
        runner: Callable[[list[str]], subprocess.CompletedProcess[str]] | None = None,
    ) -> None:
        self.app_alias: str = self.name
        self.config: dict[str, Any] = {}
        self.env: dict[str, str] = {}
        self._runner = runner or _default_runner

    def actions_metadata(self) -> dict[str, dict[str, Any]]:
        return {k: dict(v) for k, v in ACTIONS.items()}

    def initialize(self, params: Mapping[str, Any]) -> dict[str, Any]:
        self.app_alias = str(params.get("app") or self.name)
        raw_cfg = params.get("config")
        self.config = dict(raw_cfg) if isinstance(raw_cfg, Mapping) else {}
        raw_env = params.get("env")
        self.env = (
            {str(k): str(v) for k, v in raw_env.items() if v is not None}
            if isinstance(raw_env, Mapping)
            else {}
        )
        return {
            "name": self.name,
            "version": self.version,
            "provides": list(self.provides),
            "protected_path_globs": [],
            "actions": self.actions_metadata(),
        }

    def action_describe(self, _params: Mapping[str, Any]) -> dict[str, Any]:
        return {"actions": self.actions_metadata()}

    def action_run(self, params: Mapping[str, Any]) -> dict[str, Any]:
        action = str(params.get("action") or "").strip()
        if action != "assign":
            raise ValueError(f"UNKNOWN_ACTION:unknown action: {action!r}")

        raw_event = params.get("event")
        event = dict(raw_event) if isinstance(raw_event, Mapping) else {}
        repo = str(event.get("repo") or "").strip()
        pr_number = event.get("pr_number")
        read_only = bool(event.get("read_only", False))
        raw_opts = event.get("options")
        options = dict(raw_opts) if isinstance(raw_opts, Mapping) else {}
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

        cmd = [
            "gh",
            "pr",
            "edit",
            str(pr_number).strip(),
            "--repo",
            repo,
            "--add-assignee",
            ",".join(assignees),
        ]
        try:
            proc = self._runner(cmd)
        except OSError as exc:
            msg = str(exc).strip() or "gh pr edit failed"
            return _tighten_infra(msg)

        if proc.returncode == 0:
            return {"decision": "continue", "reason": "assigned", "verdict": None}

        msg = (
            (proc.stderr or "").strip()
            or (proc.stdout or "").strip()
            or "gh pr edit failed"
        )
        return _tighten_infra(msg)

    def shutdown(self, _params: Mapping[str, Any]) -> dict[str, Any]:
        return {"stopped": True}

    def handle_frame(self, frame: Any) -> tuple[dict[str, Any], bool]:
        if not isinstance(frame, Mapping):
            return _err(None, "INVALID_REQUEST", "frame must be an object"), False
        req_id = frame.get("id")
        if frame.get("api_version") != API_VERSION:
            return (
                _err(
                    req_id,
                    "UNSUPPORTED_API_VERSION",
                    f"expected api_version={API_VERSION}",
                ),
                False,
            )
        method = frame.get("method")
        if not isinstance(method, str) or not method.strip():
            return _err(req_id, "INVALID_REQUEST", "missing method"), False
        params = frame.get("params")
        if params is None:
            params = {}
        if not isinstance(params, Mapping):
            return _err(req_id, "INVALID_PARAMS", "params must be an object"), False

        if method == "initialize":
            return _ok(req_id, self.initialize(params)), False
        if method == "action.describe":
            return _ok(req_id, self.action_describe(params)), False
        if method == "action.run":
            try:
                return _ok(req_id, self.action_run(params)), False
            except ValueError as err:
                text = str(err)
                if text.startswith("UNKNOWN_ACTION:"):
                    return _err(req_id, "UNKNOWN_ACTION", text.split(":", 1)[1]), False
                return _err(req_id, "INVALID_PARAMS", text), False
            except Exception as err:  # noqa: BLE001
                return _err(req_id, "INTERNAL_ERROR", str(err)), False
        if method == "shutdown":
            return _ok(req_id, self.shutdown(params)), True
        return _err(req_id, "METHOD_NOT_FOUND", f"unknown method: {method}"), False

    def handle_line(self, raw_line: str) -> tuple[dict[str, Any] | None, bool]:
        stripped = raw_line.strip()
        if not stripped:
            return None, False
        try:
            frame = json.loads(stripped)
        except json.JSONDecodeError as err:
            return _err(None, "INVALID_JSON", f"invalid JSON: {err}"), False
        return self.handle_frame(frame)


def serve_stdio(
    app: PrAutoAssignApp,
    *,
    stdin: TextIO | None = None,
    stdout: TextIO | None = None,
) -> int:
    in_stream = stdin if stdin is not None else sys.stdin
    out_stream = stdout if stdout is not None else sys.stdout
    if stdin is None and hasattr(in_stream, "reconfigure"):
        in_stream.reconfigure(encoding="utf-8", errors="replace")
    if stdout is None and hasattr(out_stream, "reconfigure"):
        out_stream.reconfigure(encoding="utf-8")
    while True:
        raw_line = in_stream.readline()
        if not raw_line:
            break
        resp, should_exit = app.handle_line(raw_line)
        if resp is not None:
            out_stream.write(json.dumps(resp, ensure_ascii=True) + "\n")
            out_stream.flush()
        if should_exit:
            return 0
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="delivery-gate pr-auto-assign hook app"
    )
    parser.add_argument(
        "--stdio",
        action="store_true",
        help="Run the api_version=1 NDJSON protocol over stdin/stdout.",
    )
    parser.parse_args(argv)
    return serve_stdio(PrAutoAssignApp())


if __name__ == "__main__":
    raise SystemExit(main())
