"""Unit tests for shared.dg_proto stdio encoding and serialization."""

from __future__ import annotations

import io
import json
import sys
import unittest
from pathlib import Path
from unittest import mock

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from shared.dg_proto import (  # noqa: E402
    API_VERSION,
    ProtoError,
    StdioApp,
    blocked_infra_error,
    blocked_infra_verdict,
    serve_stdio,
)


def _make_echo_app() -> StdioApp:
    app = StdioApp()
    app.register("echo", lambda params: {"text": params["text"]})
    return app


class ServeStdioEncodingTests(unittest.TestCase):
    def test_cp1252_stdout_handles_non_ascii_arrow(self) -> None:
        app = _make_echo_app()
        req = {
            "api_version": API_VERSION,
            "id": 1,
            "method": "echo",
            "params": {"text": "old \u2192 new"},
        }
        shutdown = {"api_version": API_VERSION, "id": 2, "method": "shutdown"}
        in_stream = io.StringIO(
            json.dumps(req, ensure_ascii=False) + "\n" + json.dumps(shutdown) + "\n"
        )
        raw_out = io.BytesIO()
        out_stream = io.TextIOWrapper(raw_out, encoding="cp1252")

        rc = serve_stdio(app, stdin=in_stream, stdout=out_stream)

        self.assertEqual(rc, 0)
        self.assertEqual(out_stream.encoding.lower(), "cp1252")
        out_stream.flush()
        raw_text = raw_out.getvalue().decode("cp1252")
        lines = [line for line in raw_text.splitlines() if line.strip()]
        self.assertEqual(len(lines), 2)
        self.assertIn("\\u2192", lines[0])
        first = json.loads(lines[0])
        self.assertTrue(first["ok"])
        self.assertEqual(first["result"]["text"], "old \u2192 new")

    def test_default_streams_reconfigure_to_utf8(self) -> None:
        app = _make_echo_app()
        req = {
            "api_version": API_VERSION,
            "id": 1,
            "method": "echo",
            "params": {"text": "a \u2192 b"},
        }
        raw_in = io.BytesIO((json.dumps(req, ensure_ascii=False) + "\n").encode("utf-8"))
        raw_out = io.BytesIO()
        fake_in = io.TextIOWrapper(raw_in, encoding="cp1252", errors="strict")
        fake_out = io.TextIOWrapper(raw_out, encoding="cp1252", errors="strict")

        with mock.patch.object(sys, "stdin", fake_in), mock.patch.object(
            sys, "stdout", fake_out
        ):
            rc = serve_stdio(app)

        self.assertEqual(rc, 0)
        self.assertEqual(fake_in.encoding.lower(), "utf-8")
        self.assertEqual(fake_in.errors, "replace")
        self.assertEqual(fake_out.encoding.lower(), "utf-8")
        fake_out.flush()
        raw_text = raw_out.getvalue().decode("utf-8")
        self.assertIn("\\u2192", raw_text)
        resp = json.loads(raw_text.strip())
        self.assertTrue(resp["ok"])
        self.assertEqual(resp["result"]["text"], "a \u2192 b")


class CapabilitiesAndBlockedInfraTests(unittest.TestCase):
    def test_initialize_omits_empty_capabilities(self) -> None:
        app = StdioApp()
        res = app.handle_initialize({"app": "demo"})
        self.assertEqual(app.capabilities, ())
        self.assertNotIn("capabilities", res)

    def test_initialize_emits_non_empty_capabilities(self) -> None:
        class CapableApp(StdioApp):
            name = "capable-app"
            provides = ("reviewer",)
            capabilities = ("diff_check", "plan_sync")

        app = CapableApp()
        req = {
            "api_version": API_VERSION,
            "id": 1,
            "method": "initialize",
            "params": {"app": "capable-app"},
        }
        shutdown = {"api_version": API_VERSION, "id": 2, "method": "shutdown"}
        in_stream = io.StringIO(json.dumps(req) + "\n" + json.dumps(shutdown) + "\n")
        out_stream = io.StringIO()

        rc = serve_stdio(app, stdin=in_stream, stdout=out_stream)

        self.assertEqual(rc, 0)
        lines = [json.loads(line) for line in out_stream.getvalue().splitlines() if line.strip()]
        self.assertEqual(len(lines), 2)
        self.assertTrue(lines[0]["ok"])
        self.assertEqual(lines[0]["result"]["capabilities"], ["diff_check", "plan_sync"])

    def test_blocked_infra_error_defaults_and_stdio_serialization(self) -> None:
        err = blocked_infra_error("gh auth missing")
        self.assertIsInstance(err, ProtoError)
        self.assertEqual(err.code, "BLOCKED_INFRA")
        self.assertEqual(err.message, "gh auth missing")
        self.assertIsNone(err.details)

        app = StdioApp()

        def _fail_plain(_params: dict[str, object]) -> dict[str, object]:
            raise blocked_infra_error("network timeout")

        def _fail_detailed(_params: dict[str, object]) -> dict[str, object]:
            raise blocked_infra_error(
                "cli unavailable",
                code="BLOCKED_INFRA",
                details={"tool": "gh", "exit_code": 127},
            )

        app.register("plain", _fail_plain)
        app.register("detailed", _fail_detailed)

        resp_plain, should_exit_1 = app.handle_frame(
            {"api_version": API_VERSION, "id": 10, "method": "plain", "params": {}}
        )
        self.assertFalse(should_exit_1)
        self.assertEqual(
            resp_plain,
            {
                "api_version": API_VERSION,
                "id": 10,
                "ok": False,
                "error": {"code": "BLOCKED_INFRA", "message": "network timeout"},
            },
        )

        resp_detailed, should_exit_2 = app.handle_frame(
            {"api_version": API_VERSION, "id": 11, "method": "detailed", "params": {}}
        )
        self.assertFalse(should_exit_2)
        self.assertEqual(
            resp_detailed,
            {
                "api_version": API_VERSION,
                "id": 11,
                "ok": False,
                "error": {
                    "code": "BLOCKED_INFRA",
                    "message": "cli unavailable",
                    "details": {"tool": "gh", "exit_code": 127},
                },
            },
        )

    def test_blocked_infra_error_custom_code_and_call_host_details(self) -> None:
        err = blocked_infra_error("missing binary", code="CUSTOM_INFRA", details={"bin": "git"})
        self.assertEqual(err.code, "CUSTOM_INFRA")
        self.assertEqual(err.details, {"bin": "git"})

        app = StdioApp()
        host_err = {
            "api_version": API_VERSION,
            "id": "cb-1",
            "ok": False,
            "error": {
                "code": "BLOCKED_INFRA",
                "message": "host auth missing",
                "details": {"provider": "forge"},
            },
        }
        app._in_stream = io.StringIO(json.dumps(host_err) + "\n")
        app._out_stream = io.StringIO()
        with self.assertRaises(ProtoError) as ctx:
            app.call_host("host.forge_assign", {"repo": "acme/demo"})
        self.assertEqual(ctx.exception.code, "BLOCKED_INFRA")
        self.assertEqual(ctx.exception.message, "host auth missing")
        self.assertEqual(ctx.exception.details, {"provider": "forge"})

    def test_blocked_infra_verdict_structure(self) -> None:
        verdict = blocked_infra_verdict("forge offline", details={"status": 503})
        self.assertEqual(
            verdict,
            {
                "decision": "tighten",
                "reason": "forge offline",
                "verdict": {
                    "exit_code": 7,
                    "status": "BLOCKED_INFRA",
                    "allow_admin": False,
                    "reason": "forge offline",
                    "details": {"status": 503},
                },
            },
        )

        verdict_empty = blocked_infra_verdict("missing tool")
        self.assertEqual(verdict_empty["verdict"]["details"], {})


if __name__ == "__main__":
    unittest.main()
