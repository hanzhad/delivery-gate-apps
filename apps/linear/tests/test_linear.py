"""Tests for the linear app."""

from __future__ import annotations

import io
import json
import sys
import unittest
from pathlib import Path

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from linear_app import LinearApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class LinearAppTests(unittest.TestCase):
    def test_extract_validate_and_plan_tickets(self) -> None:
        calls: list[tuple[str, dict]] = []

        def fake_transport(query: str, variables: dict) -> dict:
            calls.append((query, dict(variables)))
            if "issue(id:" in query:
                if variables["id"] == "ENG-12":
                    return {"data": {"issue": {"id": "u1", "identifier": "ENG-12", "state": {"name": "In Progress", "type": "started"}}}}
                return {"data": {"issue": {"id": "u2", "identifier": "ENG-99", "state": {"name": "Done", "type": "completed"}}}}
            if "issues(filter:" in query:
                return {"data": {"issues": {"nodes": []}}}
            if "teams{nodes" in query:
                return {"data": {"teams": {"nodes": [{"id": "t-eng", "key": "ENG"}]}}}
            if "issueCreate" in query:
                title = variables["i"]["title"]
                if "Plan" in title:
                    return {"data": {"issueCreate": {"issue": {"id": "p-1", "identifier": "ENG-10"}}}}
                idx = len(calls)
                return {"data": {"issueCreate": {"issue": {"id": f"c-{idx}", "identifier": f"ENG-{idx}"}}}}
            return {"data": {}}

        app = LinearApp(transport=fake_transport)
        frames = [
            {
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {"app": "linear", "config": {"options": {"teams": ["ENG"], "default_team": "ENG"}}},
            },
            {
                "api_version": 1,
                "id": 2,
                "method": "tracker.extract_refs",
                "params": {"text": "Refs ENG-12 and OPS-5"},
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "tracker.validate_open",
                "params": {"ref": {"tracker_kind": "linear", "key": "ENG-12", "raw": "ENG-12"}},
            },
            {
                "api_version": 1,
                "id": 4,
                "method": "tracker.validate_open",
                "params": {"ref": {"tracker_kind": "linear", "key": "ENG-99", "raw": "ENG-99"}},
            },
            {
                "api_version": 1,
                "id": 5,
                "method": "tracker.ensure_plan_tickets",
                "params": {
                    "staging_branch": "feat/v2",
                    "plan": [
                        {"task_id": "t1", "title": "First", "branch": "feat/t1", "depends_on": []},
                        {"task_id": "t2", "title": "Second", "branch": "feat/t2", "depends_on": ["t1"]},
                        {"task_id": "t3", "title": "Third", "branch": "feat/t3", "depends_on": []},
                        {"task_id": "t4", "title": "Fourth", "branch": "feat/t4", "depends_on": []},
                    ],
                },
            },
            {"api_version": 1, "id": 6, "method": "shutdown", "params": {}},
        ]
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
        resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
        self.assertEqual(len(resps), 6)
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertEqual(resps[1]["result"]["refs"], [{"tracker_kind": "linear", "key": "ENG-12", "raw": "ENG-12"}])
        self.assertTrue(resps[2]["result"]["valid"])
        self.assertFalse(resps[3]["result"]["valid"])
        self.assertEqual(resps[4]["result"]["mode"], "sub_issues")
        self.assertEqual(resps[4]["result"]["parent_id"], "ENG-10")
        self.assertEqual(len(resps[4]["result"]["slice_tickets"]), 4)


if __name__ == "__main__":
    unittest.main()
