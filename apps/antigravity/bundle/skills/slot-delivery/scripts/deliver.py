#!/usr/bin/env python3
"""Thin Antigravity run_workflow bridge to `delivery-gate deliver` (api_version: 1)."""

from __future__ import annotations

import asyncio
import inspect
import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path
from typing import Any, Callable, Mapping

sys.dont_write_bytecode = True

_SENSITIVE_RE = re.compile(
    r"(?:gh[pousr]_[A-Za-z0-9_]{12,}|github_pat_[A-Za-z0-9_]{20,}|"
    r"sk-ant-[A-Za-z0-9_-]{12,}|lin_api_[A-Za-z0-9_-]{12,}|"
    r"Bearer\s+[A-Za-z0-9._-]{16,}|"
    r"([\"']?lease_token[\"']?\s*[:=]\s*[\"']?)[^\s\"',}]+([\"']?))",
    re.I,
)


def _sanitize_text(text: str) -> str:
    return _SENSITIVE_RE.sub(
        lambda m: f"{m.group(1)}[REDACTED]{m.group(2)}"
        if m.group(1) is not None
        else "[REDACTED]",
        text,
    )


def resolve_delivery_gate_bin(explicit: str | None = None) -> str:
    if explicit and explicit.strip():
        return explicit.strip()
    if env_bin := os.environ.get("DELIVERY_GATE_BIN", "").strip():
        return env_bin
    exe_name = "delivery-gate.exe" if os.name == "nt" else "delivery-gate"
    home_dir = os.environ.get("DELIVERY_GATE_HOME", "").strip()
    candidates = []
    if home_dir:
        candidates.append(Path(home_dir).expanduser() / "bin" / exe_name)
    candidates.append(Path.home() / ".delivery-gate" / "bin" / exe_name)
    for cand in candidates:
        if cand.is_file():
            return str(cand)
    for name in ("delivery-gate", "pr-gate"):
        if found := shutil.which(name):
            return found
    raise FileNotFoundError("delivery-gate binary not found")


class AntigravitySubagentRunner:
    """Invoke Antigravity `agent(...)` for `subagent.run` callbacks."""

    def __init__(
        self,
        agent_fn: Callable[..., Any],
        *,
        loop: asyncio.AbstractEventLoop | None = None,
        model: str = "inherit",
    ) -> None:
        self._agent = agent_fn
        self._loop = loop
        self._model = model

    def _build_kwargs(
        self,
        role: str,
        prompt: str,
        read_only: bool,
        context: Mapping[str, Any] | None,
    ) -> dict[str, Any]:
        ctx = {
            str(k): _sanitize_text(v) if isinstance(v, str) else v
            for k, v in (context or {}).items()
            if str(k).lower() != "lease_token"
        }
        full_prompt = _sanitize_text(
            prompt if not ctx else f"{prompt}\n\nContext: {json.dumps(ctx, sort_keys=True)}"
        )
        kw: dict[str, Any] = {
            "prompt": full_prompt,
            "role": role,
            "type_name": "self",
            "model": self._model,
            "schema": {"type": "string"},
        }
        if not read_only:
            return kw
        try:
            params = inspect.signature(self._agent).parameters
        except (TypeError, ValueError):
            params = {}
        if "read_only" not in params and not any(
            p.kind == inspect.Parameter.VAR_KEYWORD for p in params.values()
        ):
            raise RuntimeError("read_only subagent restriction unsupported")
        return {**kw, "read_only": True}

    def run_agent(
        self,
        role: str,
        prompt: str,
        *,
        read_only: bool = False,
        context: Mapping[str, Any] | None = None,
    ) -> str:
        kw = self._build_kwargs(role, prompt, read_only, context)

        async def _call() -> Any:
            res = self._agent(**kw)
            return await res if inspect.isawaitable(res) else res

        if self._loop and self._loop.is_running():
            res = asyncio.run_coroutine_threadsafe(_call(), self._loop).result()
        else:
            raw = self._agent(**kw)
            res = asyncio.run(raw) if inspect.isawaitable(raw) else raw
        return res if isinstance(res, str) else json.dumps(res)


def run_delivery(
    raw_args: Mapping[str, Any],
    *,
    agent_fn: Callable[..., Any] | None = None,
    session_id: str = "",
    transcript_path: str | Path | None = None,
    loop: asyncio.AbstractEventLoop | None = None,
    runner_override: Any = None,
    delivery_gate_bin: str | None = None,
    popen_fn: Callable[..., Any] = subprocess.Popen,
) -> dict[str, Any]:
    runner = runner_override or (
        AntigravitySubagentRunner(agent_fn, loop=loop) if agent_fn is not None else None
    )
    if runner is None:
        raise RuntimeError("agent_fn or runner_override is required")

    bin_path = resolve_delivery_gate_bin(delivery_gate_bin)
    request_payload: dict[str, Any] = dict(raw_args)
    if session_id and not request_payload.get("session_id"):
        request_payload["session_id"] = session_id
    if transcript_path and not request_payload.get("transcript_path"):
        request_payload["transcript_path"] = str(transcript_path)

    proc = popen_fn(
        [bin_path, "deliver", "--json"],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    assert proc.stdin is not None and proc.stdout is not None
    try:
        proc.stdin.write(json.dumps(request_payload, ensure_ascii=False) + "\n")
        proc.stdin.flush()

        final_result: dict[str, Any] | None = None
        for raw_line in proc.stdout:
            line = raw_line.strip()
            if not line:
                continue
            frame = json.loads(line)
            if not isinstance(frame, Mapping):
                raise RuntimeError("invalid NDJSON frame from delivery-gate deliver")
            if frame.get("method") == "subagent.run":
                req_id = frame.get("id")
                params = frame.get("params")
                pmap = params if isinstance(params, Mapping) else {}
                try:
                    output = runner.run_agent(
                        str(pmap.get("role") or "worker"),
                        str(pmap.get("prompt") or ""),
                        read_only=bool(pmap.get("read_only", False)),
                        context=pmap.get("context")
                        if isinstance(pmap.get("context"), Mapping)
                        else None,
                    )
                    reply = {
                        "api_version": 1,
                        "id": req_id,
                        "ok": True,
                        "result": {"output": str(output)},
                    }
                except Exception as exc:  # noqa: BLE001
                    reply = {
                        "api_version": 1,
                        "id": req_id,
                        "ok": False,
                        "error": {
                            "code": "SUBAGENT_ERROR",
                            "message": _sanitize_text(str(exc)),
                        },
                    }
                proc.stdin.write(json.dumps(reply, ensure_ascii=False) + "\n")
                proc.stdin.flush()
            elif frame.get("type") == "result":
                res = frame.get("result")
                out = dict(res) if isinstance(res, Mapping) else {}
                out.setdefault("ok", bool(frame.get("ok", False)))
                final_result = out
                break

        proc.stdin.close()
        rc = proc.wait(timeout=10)
        stderr_txt = proc.stderr.read() if proc.stderr is not None else ""
        if final_result is None:
            raise RuntimeError(
                stderr_txt.strip() or f"delivery-gate deliver exited ({rc}) without result"
            )
        if rc != 0 and final_result.get("ok") is True:
            final_result["ok"] = False
        return final_result
    finally:
        if proc.poll() is None:
            proc.terminate()


async def run_delivery_workflow() -> dict[str, Any]:
    return await asyncio.to_thread(
        run_delivery,
        globals().get("args") or {},
        agent_fn=globals()["agent"],
        session_id=str(globals().get("CONVERSATION_ID") or ""),
        transcript_path=globals().get("TRANSCRIPT_PATH")
        or globals().get("transcript_path"),
        loop=asyncio.get_running_loop(),
    )


if "agent" in globals():
    try:
        asyncio.get_running_loop()
        asyncio.ensure_future(run_delivery_workflow())
    except RuntimeError:
        print(json.dumps(asyncio.run(run_delivery_workflow()), ensure_ascii=False, indent=2))
