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

from shared.dg_proto import API_VERSION, StdioApp, serve_stdio  # noqa: E402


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


if __name__ == "__main__":
    unittest.main()
