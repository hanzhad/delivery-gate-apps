"""Lightweight stdlib NDJSON protocol helper for delivery-gate v3 apps (api_version: 1)."""

from __future__ import annotations

import argparse
import json
import sys
from typing import Any, Callable, Mapping, TextIO

API_VERSION = 1


class ProtoError(RuntimeError):
    """Structured JSON-over-stdio error."""

    def __init__(
        self,
        code: str,
        message: str,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        super().__init__(message)
        self.code = str(code)
        self.message = str(message)
        self.details: dict[str, Any] | None = (
            dict(details) if isinstance(details, Mapping) else None
        )


def ok_response(req_id: Any, result: Any) -> dict[str, Any]:
    return {
        "api_version": API_VERSION,
        "id": req_id,
        "ok": True,
        "result": result if result is not None else {},
    }


def error_response(
    req_id: Any,
    code: str,
    message: str,
    *,
    details: Mapping[str, Any] | None = None,
) -> dict[str, Any]:
    err_obj: dict[str, Any] = {"code": str(code), "message": str(message)}
    if isinstance(details, Mapping):
        err_obj["details"] = dict(details)
    return {
        "api_version": API_VERSION,
        "id": req_id,
        "ok": False,
        "error": err_obj,
    }


def blocked_infra_error(
    message: str,
    *,
    code: str = "BLOCKED_INFRA",
    details: Mapping[str, Any] | None = None,
) -> ProtoError:
    """Build a structured ProtoError for infrastructure failures."""
    return ProtoError(code, message, details=details)


def blocked_infra_verdict(
    reason: str,
    *,
    details: Mapping[str, Any] | None = None,
) -> dict[str, Any]:
    """Build a structured hook verdict dict for BLOCKED_INFRA (exit_code=7)."""
    msg = str(reason)
    return {
        "decision": "tighten",
        "reason": msg,
        "verdict": {
            "exit_code": 7,
            "status": "BLOCKED_INFRA",
            "allow_admin": False,
            "reason": msg,
            "details": dict(details) if isinstance(details, Mapping) else {},
        },
    }


class StdioApp:
    """Base dispatcher for api_version=1 NDJSON apps."""

    name: str = "app"
    version: str = "0.1.0"
    provides: tuple[str, ...] = ()
    capabilities: tuple[str, ...] = ()
    protected_path_globs: tuple[str, ...] = ()
    run_last: bool = False
    counts_toward_breaker: bool = False

    def __init__(self) -> None:
        self.app_alias: str = self.name
        self.config: dict[str, Any] = {}
        self.env: dict[str, str] = {}
        self._handlers: dict[str, Callable[[dict[str, Any]], Any]] = {}
        self._in_stream: TextIO | None = None
        self._out_stream: TextIO | None = None
        self._cb_seq: int = 0

    def call_host(
        self, method: str, params: Mapping[str, Any] | None = None
    ) -> Any:
        if self._in_stream is None or self._out_stream is None:
            raise ProtoError("HOST_UNAVAILABLE", "host stdio streams are not bound")
        self._cb_seq += 1
        req_id = f"cb-{self._cb_seq}"
        frame = {
            "api_version": API_VERSION,
            "id": req_id,
            "method": method,
            "params": dict(params) if params is not None else {},
        }
        self._out_stream.write(json.dumps(frame, ensure_ascii=True) + "\n")
        self._out_stream.flush()
        while True:
            raw_line = self._in_stream.readline()
            if not raw_line:
                raise ProtoError("HOST_EOF", f"unexpected EOF waiting for {method}")
            if raw_line.strip():
                break
        try:
            resp = json.loads(raw_line)
        except json.JSONDecodeError as err:
            raise ProtoError("INVALID_JSON", f"invalid host JSON: {err}") from err
        if not isinstance(resp, Mapping):
            raise ProtoError("PROTOCOL_ERROR", "host response must be an object")
        if resp.get("api_version") != API_VERSION or resp.get("id") != req_id:
            raise ProtoError("PROTOCOL_ERROR", f"unexpected host response for {method}")
        if not resp.get("ok"):
            err_obj = resp.get("error")
            if isinstance(err_obj, Mapping):
                code = str(err_obj.get("code") or "HOST_ERROR")
                msg = str(err_obj.get("message") or f"{method} failed")
                raw_details = err_obj.get("details")
                details = (
                    dict(raw_details) if isinstance(raw_details, Mapping) else None
                )
            else:
                code = "HOST_ERROR"
                msg = f"{method} failed"
                details = None
            raise ProtoError(code, msg, details=details)
        return resp.get("result")

    def register(
        self, method: str, handler: Callable[[dict[str, Any]], Any]
    ) -> None:
        self._handlers[method] = handler

    def actions_metadata(self) -> dict[str, dict[str, Any]]:
        return {}

    def on_initialize(self, params: dict[str, Any]) -> None:
        self.app_alias = str(params.get("app") or self.name)
        raw_cfg = params.get("config")
        self.config = dict(raw_cfg) if isinstance(raw_cfg, Mapping) else {}
        raw_env = params.get("env")
        self.env = (
            {str(k): str(v) for k, v in raw_env.items() if v is not None}
            if isinstance(raw_env, Mapping)
            else {}
        )

    def handle_initialize(self, params: dict[str, Any]) -> dict[str, Any]:
        self.on_initialize(params)
        out: dict[str, Any] = {
            "name": self.name,
            "version": self.version,
            "provides": list(self.provides),
            "protected_path_globs": list(self.protected_path_globs),
            "actions": self.actions_metadata(),
        }
        if getattr(self, "capabilities", ()):
            out["capabilities"] = list(self.capabilities)
        if getattr(self, "run_last", False):
            out["run_last"] = True
        if getattr(self, "counts_toward_breaker", False):
            out["counts_toward_breaker"] = True
        return out

    def handle_shutdown(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"stopped": True}

    def handle_frame(self, frame: Any) -> tuple[dict[str, Any], bool]:
        if not isinstance(frame, Mapping):
            return error_response(None, "INVALID_REQUEST", "frame must be an object"), False
        req_id = frame.get("id")
        if frame.get("api_version") != API_VERSION:
            return (
                error_response(
                    req_id,
                    "UNSUPPORTED_API_VERSION",
                    f"expected api_version={API_VERSION}",
                ),
                False,
            )
        method = frame.get("method")
        if not isinstance(method, str) or not method.strip():
            return error_response(req_id, "INVALID_REQUEST", "missing method"), False
        params = frame.get("params")
        if params is None:
            params = {}
        if not isinstance(params, Mapping):
            return error_response(req_id, "INVALID_PARAMS", "params must be an object"), False
        pdict = dict(params)
        try:
            if method == "initialize":
                return ok_response(req_id, self.handle_initialize(pdict)), False
            if method == "shutdown":
                return ok_response(req_id, self.handle_shutdown(pdict)), True
            handler = self._handlers.get(method)
            if handler is None:
                return (
                    error_response(
                        req_id, "METHOD_NOT_FOUND", f"unknown method: {method}"
                    ),
                    False,
                )
            result = handler(pdict)
            return ok_response(req_id, result), False
        except ProtoError as err:
            return (
                error_response(req_id, err.code, err.message, details=err.details),
                False,
            )
        except PermissionError as err:
            return error_response(req_id, "PERMISSION_DENIED", str(err)), False
        except FileNotFoundError as err:
            return error_response(req_id, "NOT_FOUND", str(err)), False
        except (ValueError, KeyError, TypeError) as err:
            return error_response(req_id, "INVALID_PARAMS", str(err)), False
        except Exception as err:  # noqa: BLE001
            return error_response(req_id, "INTERNAL_ERROR", str(err)), False

    def handle_line(self, raw_line: str) -> tuple[dict[str, Any] | None, bool]:
        stripped = raw_line.strip()
        if not stripped:
            return None, False
        try:
            frame = json.loads(stripped)
        except json.JSONDecodeError as err:
            return error_response(None, "INVALID_JSON", f"invalid JSON: {err}"), False
        return self.handle_frame(frame)


def serve_stdio(
    app: StdioApp,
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
    app._in_stream = in_stream
    app._out_stream = out_stream
    try:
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
    finally:
        app._in_stream = None
        app._out_stream = None
    return 0


def run_cli(
    factory: Callable[[], StdioApp],
    description: str,
    argv: list[str] | None = None,
) -> int:
    parser = argparse.ArgumentParser(description=description)
    parser.add_argument(
        "--stdio",
        action="store_true",
        help="Run the api_version=1 NDJSON protocol over stdin/stdout.",
    )
    parser.parse_args(argv)
    return serve_stdio(factory())
