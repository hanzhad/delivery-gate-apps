"""Tests for the linear app."""

from __future__ import annotations

import io
import json
import os
import sys
import tempfile
import time
import unittest
import urllib.error
from pathlib import Path
from unittest import mock

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from linear_app import LinearApp  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class _FakeHttpResponse:
    def __init__(self, payload: dict) -> None:
        self._raw = json.dumps(payload).encode("utf-8")

    def read(self) -> bytes:
        return self._raw

    def __enter__(self) -> _FakeHttpResponse:
        return self

    def __exit__(self, *_args: object) -> None:
        return None


class LinearAppTests(unittest.TestCase):
    def test_manifest_version_required_option_and_option_weakening(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertRegex(manifest["version"], r"^\d+\.\d+\.\d+")
        self.assertIn("LINEAR_API_KEY", manifest["env_allowlist"])
        props = manifest["agent"]["options_schema"]["properties"]
        self.assertIn("required", props)
        self.assertEqual(props["required"]["type"], "boolean")
        self.assertIs(props["required"]["default"], True)
        self.assertEqual(manifest["option_weakening"]["required"], "false")

    def test_extract_refs_ignores_encoding_and_hash_prefixes(self) -> None:
        app = LinearApp()
        app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "linear", "config": {"options": {"teams": ["*"]}}},
        })
        res, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.extract_refs",
            "params": {
                "text": "Use UTF-8, SHA-256, ISO-8601, UTF-16, SHA-512; fixes ENG-42 and OPS-7."
            },
        })
        self.assertTrue(res["ok"])
        keys = [r["key"] for r in res["result"]["refs"]]
        self.assertEqual(keys, ["ENG-42", "OPS-7"])

    def test_api_key_from_self_env_and_os_environ(self) -> None:
        seen_auth: list[str | None] = []

        def fake_urlopen(req, timeout=20):
            seen_auth.append(req.get_header("Authorization"))
            body = json.loads(req.data.decode("utf-8"))
            query = body.get("query", "")
            if "issue(id:" in query:
                return _FakeHttpResponse({
                    "data": {
                        "issue": {
                            "id": "u1",
                            "identifier": "ENG-12",
                            "state": {"name": "In Progress", "type": "started"},
                        }
                    }
                })
            return _FakeHttpResponse({
                "data": {
                    "viewer": {"id": "v1"},
                    "organization": {"id": "org1"},
                    "teams": {"nodes": [{"id": "t1", "key": "ENG"}]},
                }
            })

        with mock.patch.dict(os.environ, {}, clear=True), mock.patch(
            "urllib.request.urlopen", side_effect=fake_urlopen
        ):
            app_host_env = LinearApp()
            app_host_env.handle_frame({
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {
                    "app": "linear",
                    "config": {"options": {"teams": ["ENG"]}},
                    "env": {"LINEAR_API_KEY": "lin_from_self_env"},
                },
            })
            h1, _ = app_host_env.handle_frame({
                "api_version": 1,
                "id": 2,
                "method": "tracker.health",
                "params": {},
            })
            self.assertTrue(h1["ok"])
            self.assertIn(
                str(h1["result"].get("status") or "").upper(),
                ("OK", "HEALTHY", "READY"),
            )
            self.assertEqual(seen_auth[-1], "lin_from_self_env")

            app_missing = LinearApp()
            app_missing.handle_frame({
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {"app": "linear", "config": {"options": {"teams": ["ENG"]}}, "env": {}},
            })
            h_missing, _ = app_missing.handle_frame({
                "api_version": 1,
                "id": 2,
                "method": "tracker.health",
                "params": {},
            })
            self.assertTrue(h_missing["ok"])
            self.assertEqual(h_missing["result"]["status"], "BLOCKED_INFRA")
            self.assertEqual(len(seen_auth), 1)

        with mock.patch.dict(os.environ, {"LINEAR_API_KEY": "lin_from_os_env"}, clear=True), mock.patch(
            "urllib.request.urlopen", side_effect=fake_urlopen
        ):
            app_os = LinearApp()
            app_os.handle_frame({
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {"app": "linear", "config": {"options": {"teams": ["ENG"]}}, "env": {}},
            })
            v_os, _ = app_os.handle_frame({
                "api_version": 1,
                "id": 2,
                "method": "tracker.validate_open",
                "params": {"key": "ENG-12"},
            })
            self.assertTrue(v_os["result"]["valid"])
            self.assertEqual(v_os["result"]["status"], "VALID")
            self.assertEqual(seen_auth[-1], "lin_from_os_env")

    def test_tracker_health_blocked_infra_on_network_and_http_errors(self) -> None:
        errors = [
            urllib.error.URLError("connection refused"),
            urllib.error.HTTPError("https://api.linear.app/graphql", 503, "Unavailable", {}, None),
            urllib.error.HTTPError("https://api.linear.app/graphql", 429, "Rate Limited", {}, None),
        ]
        for err in errors:
            with mock.patch.dict(os.environ, {}, clear=True), mock.patch(
                "urllib.request.urlopen", side_effect=err
            ):
                app = LinearApp()
                app.handle_frame({
                    "api_version": 1,
                    "id": 1,
                    "method": "initialize",
                    "params": {
                        "app": "linear",
                        "config": {"options": {"teams": ["ENG"]}},
                        "env": {"LINEAR_API_KEY": "lin_key"},
                    },
                })
                res, _ = app.handle_frame({
                    "api_version": 1,
                    "id": 2,
                    "method": "tracker.health",
                    "params": {},
                })
                self.assertTrue(res["ok"])
                self.assertEqual(res["result"]["status"], "BLOCKED_INFRA")
                self.assertTrue(res["result"].get("error") or res["result"].get("reason"))

    def test_validate_open_statuses_teams_and_blocked_infra(self) -> None:
        calls: list[str] = []

        def fake_transport(query: str, variables: dict) -> dict:
            calls.append(variables.get("id", ""))
            issue_id = variables.get("id")
            if issue_id in ("ENG-12", "OPS-5"):
                return {
                    "data": {
                        "issue": {
                            "id": f"id-{issue_id}",
                            "identifier": issue_id,
                            "state": {"name": "In Progress", "type": "started"},
                        }
                    }
                }
            if issue_id == "ENG-99":
                return {
                    "data": {
                        "issue": {
                            "id": "id-99",
                            "identifier": "ENG-99",
                            "state": {"name": "Done", "type": "completed"},
                        }
                    }
                }
            if issue_id == "ENG-100":
                return {
                    "data": {
                        "issue": {
                            "id": "id-100",
                            "identifier": "ENG-100",
                            "state": {"name": "Canceled", "type": "canceled"},
                        }
                    }
                }
            if issue_id == "ENG-404":
                return {"data": {"issue": None}}
            raise RuntimeError("boom")

        app = LinearApp(transport=fake_transport)
        app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "linear", "config": {"options": {"teams": ["ENG"]}}},
        })

        valid_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.validate_open",
            "params": {"key": "ENG-12"},
        })
        self.assertTrue(valid_res["result"]["valid"])
        self.assertEqual(valid_res["result"]["status"], "VALID")

        for closed_key in ("ENG-99", "ENG-100", "ENG-404"):
            inv_res, _ = app.handle_frame({
                "api_version": 1,
                "id": 3,
                "method": "tracker.validate_open",
                "params": {"key": closed_key},
            })
            self.assertFalse(inv_res["result"]["valid"])
            self.assertEqual(inv_res["result"]["status"], "INVALID")

        calls_before = len(calls)
        out_of_scope, _ = app.handle_frame({
            "api_version": 1,
            "id": 4,
            "method": "tracker.validate_open",
            "params": {"key": "OPS-5"},
        })
        self.assertFalse(out_of_scope["result"]["valid"])
        self.assertEqual(out_of_scope["result"]["status"], "INVALID")
        self.assertEqual(len(calls), calls_before)

        override_denied, _ = app.handle_frame({
            "api_version": 1,
            "id": 5,
            "method": "tracker.validate_open",
            "params": {"key": "ENG-12", "options": {"teams": ["OPS"]}},
        })
        self.assertFalse(override_denied["result"]["valid"])
        self.assertEqual(override_denied["result"]["status"], "INVALID")

        override_allowed, _ = app.handle_frame({
            "api_version": 1,
            "id": 6,
            "method": "tracker.validate_open",
            "params": {"key": "OPS-5", "options": {"teams": ["OPS"]}},
        })
        self.assertTrue(override_allowed["result"]["valid"])
        self.assertEqual(override_allowed["result"]["status"], "VALID")

        malformed, _ = app.handle_frame({
            "api_version": 1,
            "id": 7,
            "method": "tracker.validate_open",
            "params": {"key": "not-a-key"},
        })
        self.assertFalse(malformed["result"]["valid"])
        self.assertEqual(malformed["result"]["status"], "INVALID")

        # HTTP 429, HTTP 502, URLError, and missing LINEAR_API_KEY all return BLOCKED_INFRA.
        with mock.patch.dict(os.environ, {}, clear=True):
            app_nokey = LinearApp()
            app_nokey.handle_frame({
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {"app": "linear", "config": {"options": {"teams": ["ENG"]}}, "env": {}},
            })
            nokey_res, _ = app_nokey.handle_frame({
                "api_version": 1,
                "id": 2,
                "method": "tracker.validate_open",
                "params": {"key": "ENG-12"},
            })
            self.assertFalse(nokey_res["result"]["valid"])
            self.assertEqual(nokey_res["result"]["status"], "BLOCKED_INFRA")

        for err in (
            urllib.error.HTTPError("https://api.linear.app/graphql", 429, "Rate Limited", {}, None),
            urllib.error.HTTPError("https://api.linear.app/graphql", 502, "Bad Gateway", {}, None),
            urllib.error.URLError("timeout"),
        ):
            with mock.patch.dict(os.environ, {}, clear=True), mock.patch(
                "urllib.request.urlopen", side_effect=err
            ):
                app_net = LinearApp()
                app_net.handle_frame({
                    "api_version": 1,
                    "id": 1,
                    "method": "initialize",
                    "params": {
                        "app": "linear",
                        "config": {"options": {"teams": ["ENG"]}},
                        "env": {"LINEAR_API_KEY": "lin_key"},
                    },
                })
                net_res, _ = app_net.handle_frame({
                    "api_version": 1,
                    "id": 2,
                    "method": "tracker.validate_open",
                    "params": {"key": "ENG-12"},
                })
                self.assertFalse(net_res["result"]["valid"])
                self.assertEqual(net_res["result"]["status"], "BLOCKED_INFRA")

    def test_ensure_plan_tickets_preserves_description_relations_and_child_pagination(self) -> None:
        # 1) Preserve existing description and - [x] items when len <= 3.
        updates: list[str] = []

        def checklist_transport(query: str, variables: dict) -> dict:
            if "issues(filter:" in query:
                return {
                    "data": {
                        "issues": {
                            "nodes": [
                                {
                                    "id": "p-1",
                                    "identifier": "ENG-10",
                                    "title": "[feat/s2] Plan",
                                    "description": (
                                        "<!-- plan:feat/s2 -->\nfeat/s2\n\n"
                                        "Context: preserve me\n"
                                        "- [x] t1: First (Part of ENG-10)\n"
                                        "- [ ] t2: Second (Part of ENG-10)"
                                    ),
                                    "state": {"type": "started"},
                                    "team": {"id": "t-eng"},
                                    "children": {"nodes": []},
                                }
                            ]
                        }
                    }
                }
            if "issueUpdate" in query:
                updates.append(variables.get("d") or (variables.get("input") or {}).get("description") or "")
                return {"data": {"issueUpdate": {"success": True}}}
            return {"data": {}}

        app1 = LinearApp(transport=checklist_transport)
        app1.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "linear", "config": {"options": {"teams": ["ENG"], "default_team": "ENG"}}},
        })
        chk_res, _ = app1.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.ensure_plan_tickets",
            "params": {
                "staging_branch": "feat/s2",
                "plan": [
                    {"task_id": "t1", "title": "First"},
                    {"task_id": "t2", "title": "Second"},
                    {"task_id": "t3", "title": "Third"},
                ],
            },
        })
        self.assertTrue(chk_res["ok"])
        self.assertEqual(chk_res["result"]["mode"], "checklist")
        self.assertEqual(len(updates), 1)
        self.assertIn("Context: preserve me", updates[0])
        self.assertIn("- [x] t1: First", updates[0])
        self.assertIn("- [ ] t3: Third", updates[0])

        # 2) Child pagination, canceled child filtering, and idempotent issueRelationCreate.
        created_titles: list[str] = []
        created_relations: list[dict] = []

        def sub_transport(query: str, variables: dict) -> dict:
            if "issues(filter:" in query:
                return {
                    "data": {
                        "issues": {
                            "nodes": [
                                {
                                    "id": "p-2",
                                    "identifier": "ENG-20",
                                    "title": "[feat/s4] Plan",
                                    "description": "<!-- plan:feat/s4 -->\nfeat/s4",
                                    "state": {"type": "started"},
                                    "team": {"id": "t-eng"},
                                    "children": {
                                        "nodes": [
                                            {
                                                "id": "c-canceled",
                                                "identifier": "ENG-21",
                                                "title": "[t1] One",
                                                "description": "<!-- task:ENG-20:t1 -->\nPart of ENG-20\nt1",
                                                "state": {"type": "canceled"},
                                            },
                                            {
                                                "id": "c-2",
                                                "identifier": "ENG-22",
                                                "title": "[t2] Two",
                                                "description": "<!-- task:ENG-20:t2 -->\nPart of ENG-20\nt2",
                                                "state": {"type": "started"},
                                                "relations": {"nodes": []},
                                                "inverseRelations": {"nodes": []},
                                            },
                                        ],
                                        "pageInfo": {"hasNextPage": True, "endCursor": "cur-1"},
                                    },
                                }
                            ],
                            "pageInfo": {"hasNextPage": False, "endCursor": None},
                        }
                    }
                }
            if "children" in query and variables.get("after") == "cur-1":
                page_children = {
                    "nodes": [
                        {
                            "id": "c-3",
                            "identifier": "ENG-23",
                            "title": "[t3] Three",
                            "description": "<!-- task:ENG-20:t3 -->\nPart of ENG-20\nt3",
                            "state": {"type": "started"},
                            "relations": {
                                "nodes": [
                                    {"type": "blocks", "relatedIssue": {"id": "c-4", "identifier": "ENG-24"}}
                                ]
                            },
                            "inverseRelations": {"nodes": []},
                        },
                        {
                            "id": "c-4",
                            "identifier": "ENG-24",
                            "title": "[t4] Four",
                            "description": "<!-- task:ENG-20:t4 -->\nPart of ENG-20\nt4",
                            "state": {"type": "unstarted"},
                            "relations": {"nodes": []},
                            "inverseRelations": {
                                "nodes": [
                                    {"type": "blocks", "issue": {"id": "c-3", "identifier": "ENG-23"}}
                                ]
                            },
                        },
                    ],
                    "pageInfo": {"hasNextPage": False, "endCursor": None},
                }
                return {"data": {"issue": {"children": page_children}}}
            if "issueCreate" in query:
                created_titles.append(variables["i"]["title"])
                return {"data": {"issueCreate": {"issue": {"id": "c-1-new", "identifier": "ENG-25"}}}}
            if "issueRelationCreate" in query:
                created_relations.append(dict(variables["i"]))
                return {"data": {"issueRelationCreate": {"success": True}}}
            return {"data": {}}

        app2 = LinearApp(transport=sub_transport)
        app2.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "linear", "config": {"options": {"teams": ["ENG"], "default_team": "ENG"}}},
        })
        sub_res, _ = app2.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.ensure_plan_tickets",
            "params": {
                "staging_branch": "feat/s4",
                "plan": [
                    {"task_id": "t1", "title": "One", "depends_on": []},
                    {"task_id": "t2", "title": "Two", "depends_on": ["t1"]},
                    {"task_id": "t3", "title": "Three", "depends_on": []},
                    {"task_id": "t4", "title": "Four", "depends_on": ["t3"]},
                ],
            },
        })
        self.assertTrue(sub_res["ok"])
        self.assertEqual(sub_res["result"]["mode"], "sub_issues")
        self.assertEqual(
            sub_res["result"]["slice_tickets"],
            {"t1": "ENG-25", "t2": "ENG-22", "t3": "ENG-23", "t4": "ENG-24"},
        )
        self.assertEqual(created_titles, ["[t1] One"])
        self.assertEqual(
            created_relations,
            [{"type": "blocks", "issueId": "c-1-new", "relatedIssueId": "c-2"}],
        )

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
        self.assertEqual(resps[0]["result"]["version"], "0.3.0")
        self.assertEqual(resps[1]["result"]["refs"], [{"tracker_kind": "linear", "key": "ENG-12", "raw": "ENG-12"}])
        self.assertTrue(resps[2]["result"]["valid"])
        self.assertFalse(resps[3]["result"]["valid"])
        self.assertEqual(resps[4]["result"]["mode"], "sub_issues")
        self.assertEqual(resps[4]["result"]["parent_id"], "ENG-10")
        self.assertEqual(len(resps[4]["result"]["slice_tickets"]), 4)

    def test_explicit_team_key_matching_ignored_prose_prefix_validates_and_extracts(self) -> None:
        def fake_transport(_query: str, variables: dict) -> dict:
            if variables.get("id") == "MD-12":
                return {
                    "data": {
                        "issue": {
                            "id": "id-md-12",
                            "identifier": "MD-12",
                            "state": {"name": "In Progress", "type": "started"},
                        }
                    }
                }
            return {"data": {"issue": None}}

        app = LinearApp(transport=fake_transport)
        app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "linear", "config": {"options": {"teams": ["MD"]}}},
        })

        ext_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.extract_refs",
            "params": {"text": "Use UTF-8 and MD-12", "options": {"teams": ["MD"]}},
        })
        self.assertTrue(ext_res["ok"])
        self.assertEqual([r["key"] for r in ext_res["result"]["refs"]], ["MD-12"])

        val_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.validate_open",
            "params": {"key": "MD-12", "options": {"teams": ["MD"]}},
        })
        self.assertTrue(val_res["ok"])
        self.assertTrue(val_res["result"]["valid"])
        self.assertEqual(val_res["result"]["status"], "VALID")


class LinearGuardAndEpicTests(unittest.TestCase):
    def _init_app(
        self,
        *,
        transport=None,
        state_dir: Path | None = None,
        teams: list[str] | None = None,
        extra_env: dict[str, str] | None = None,
    ) -> tuple[LinearApp, dict]:
        app = LinearApp(transport=transport)
        env = dict(extra_env or {})
        if state_dir is not None:
            env["state_dir"] = str(state_dir)
        resp, _ = app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {
                "app": "linear",
                "config": {"options": {"teams": teams if teams is not None else ["ENG"]}},
                "env": env,
            },
        })
        self.assertTrue(resp["ok"], resp)
        return app, resp["result"]

    def _guard(
        self,
        app: LinearApp,
        tool_name: str,
        *,
        tokens: list[str] | None = None,
        args: dict | None = None,
        context: dict | None = None,
        req_id: int = 2,
    ) -> dict:
        resp, _ = app.handle_frame({
            "api_version": 1,
            "id": req_id,
            "method": "guard.eval",
            "params": {
                "tool_name": tool_name,
                "tokens": tokens or [],
                "args": args,
                "context": context or {},
            },
        })
        self.assertTrue(resp["ok"], resp)
        return resp["result"]

    def _assert_allow(self, result: dict) -> None:
        dec = result.get("decision") or {}
        self.assertEqual(dec.get("action"), "allow", result)

    def _assert_deny(self, result: dict) -> None:
        dec = result.get("decision") or {}
        self.assertEqual(dec.get("action"), "deny", result)
        self.assertTrue(str(dec.get("reason") or "").strip(), result)

    def test_manifest_provides_guard_and_preserves_env(self) -> None:
        manifest = json.loads((_APP_DIR / "app.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest.get("provides"), ["tracker", "guard"])
        self.assertEqual(manifest.get("env_allowlist"), ["LINEAR_API_KEY"])
        self.assertEqual(manifest.get("env_prefixes"), ["LINEAR_"])

        _, init_res = self._init_app()
        self.assertEqual(init_res.get("provides"), ["tracker", "guard"])

    def test_guard_allows_save_issue_without_ask_or_deny(self) -> None:
        calls: list[str] = []

        def fail_transport(query: str, variables: dict) -> dict:
            calls.append(query)
            raise AssertionError(f"unexpected GraphQL call: {query}")

        app, _ = self._init_app(transport=fail_transport)
        ctx = {
            "workspace_id": "ws-1",
            "branch": "feat/no-ticket-yet",
            "task_id": "",
            "active_roles": {"tracker": {"enabled": True}},
        }
        cases = (
            ("save_issue", {"title": "New task", "team": "ENG"}),
            ("mcp_linear_save_issue", {"title": "New task"}),
            ("call_mcp_tool", {"ServerName": "linear_linear", "ToolName": "save_issue", "Arguments": {"title": "New"}}),
        )
        for tool, args in cases:
            with self.subTest(tool=tool):
                self._assert_allow(self._guard(app, tool, args=args, context=ctx))
        self.assertEqual(calls, [])

    def test_extract_refs_branch_case_insensitive(self) -> None:
        app_eng, _ = self._init_app(teams=["ENG"])
        for text, expected in (
            ("feat/eng-42-guard", ["ENG-42"]),
            ("fix/eng-42-and-ENG-42", ["ENG-42"]),
            ("feat/ops-7-other", []),
        ):
            with self.subTest(text=text):
                res, _ = app_eng.handle_frame({
                    "api_version": 1,
                    "id": 2,
                    "method": "tracker.extract_refs",
                    "params": {"text": text},
                })
                self.assertTrue(res["ok"], res)
                self.assertEqual([r["key"] for r in res["result"]["refs"]], expected)

        app_all, _ = self._init_app(teams=["*"])
        res_all, _ = app_all.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.extract_refs",
            "params": {"text": "chore/utf-8-sha-256-eng-7"},
        })
        self.assertEqual([r["key"] for r in res_all["result"]["refs"]], ["ENG-7"])

        res_md, _ = app_all.handle_frame({
            "api_version": 1,
            "id": 4,
            "method": "tracker.extract_refs",
            "params": {"text": "feat/md-12-docs", "options": {"teams": ["MD"]}},
        })
        self.assertEqual([r["key"] for r in res_md["result"]["refs"]], ["MD-12"])

    def test_validate_open_and_get_tickets_with_parent_epic(self) -> None:
        queries: list[str] = []

        def epic_transport(query: str, variables: dict) -> dict:
            queries.append(query)
            issue_id = variables.get("id")
            if issue_id == "ENG-42":
                return {
                    "data": {
                        "issue": {
                            "id": "u-42",
                            "identifier": "ENG-42",
                            "title": "Add guard",
                            "description": "Problem\nBoundaries",
                            "state": {"name": "In Progress", "type": "started"},
                            "parent": {
                                "identifier": "ENG-10",
                                "title": "Parent epic",
                                "description": "Epic context",
                                "state": {"name": "Backlog", "type": "backlog"},
                            },
                        }
                    }
                }
            if issue_id == "ENG-43":
                return {
                    "data": {
                        "issue": {
                            "id": "u-43",
                            "identifier": "ENG-43",
                            "title": "Standalone",
                            "description": "Body",
                            "state": {"name": "Todo", "type": "unstarted"},
                            "parent": None,
                        }
                    }
                }
            if issue_id == "ENG-44":
                return {
                    "data": {
                        "issue": {
                            "id": "u-44",
                            "identifier": "ENG-44",
                            "title": "Done",
                            "description": "Finished",
                            "state": {"name": "Done", "type": "completed"},
                            "parent": None,
                        }
                    }
                }
            return {"data": {"issue": None}}

        app, _ = self._init_app(transport=epic_transport)

        val_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "tracker.validate_open",
            "params": {"key": "ENG-42"},
        })
        self.assertTrue(val_res["ok"], val_res)
        vr = val_res["result"]
        self.assertEqual(vr["status"], "VALID")
        self.assertTrue(vr["valid"])
        self.assertIn("parent", queries[-1])
        self.assertIn("description", queries[-1])
        self.assertIn("title", queries[-1])
        self.assertEqual(
            vr["tickets"],
            [
                {
                    "key": "ENG-42",
                    "title": "Add guard",
                    "body": "Problem\nBoundaries",
                    "state": "open",
                    "parent": {
                        "key": "ENG-10",
                        "title": "Parent epic",
                        "body": "Epic context",
                        "state": "open",
                    },
                }
            ],
        )

        get_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 3,
            "method": "tracker.get_tickets",
            "params": {"refs": [{"tracker_kind": "linear", "key": "ENG-43", "raw": "ENG-43"}]},
        })
        self.assertEqual(get_res["result"]["status"], "VALID")
        self.assertIsNone(get_res["result"]["tickets"][0]["parent"])

        closed_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 4,
            "method": "tracker.get_tickets",
            "params": {"refs": [{"tracker_kind": "linear", "key": "ENG-44", "raw": "ENG-44"}]},
        })
        self.assertEqual(closed_res["result"]["status"], "INVALID")
        self.assertEqual(closed_res["result"]["tickets"][0]["state"], "closed")

        missing_res, _ = app.handle_frame({
            "api_version": 1,
            "id": 5,
            "method": "tracker.get_tickets",
            "params": {"refs": [{"tracker_kind": "linear", "key": "ENG-404", "raw": "ENG-404"}]},
        })
        self.assertEqual(missing_res["result"]["status"], "INVALID")
        self.assertEqual(missing_res["result"]["tickets"], [])

        with mock.patch.dict(os.environ, {}, clear=True):
            infra_app, _ = self._init_app()
            infra_res, _ = infra_app.handle_frame({
                "api_version": 1,
                "id": 2,
                "method": "tracker.get_tickets",
                "params": {"refs": [{"tracker_kind": "linear", "key": "ENG-42", "raw": "ENG-42"}]},
            })
            self.assertEqual(infra_res["result"]["status"], "BLOCKED_INFRA")
            self.assertEqual(infra_res["result"]["tickets"], [])

    def test_guard_context_tickets_and_disabled_tracker_role(self) -> None:
        calls: list[str] = []

        def fail_transport(query: str, variables: dict) -> dict:
            calls.append(query)
            raise AssertionError(f"unexpected GraphQL call: {query}")

        app, _ = self._init_app(transport=fail_transport)
        open_ticket = {"key": "ENG-42", "title": "T", "body": "", "state": "open", "parent": None}
        closed_ticket = {"key": "ENG-42", "title": "T", "body": "", "state": "closed", "parent": None}

        self._assert_allow(
            self._guard(
                app,
                "slot_edit",
                args={"path": "src/app.py"},
                context={"active_roles": {"tracker": {"enabled": True}}, "tickets": [open_ticket]},
            )
        )
        self._assert_deny(
            self._guard(
                app,
                "slot_edit",
                args={"path": "src/app.py"},
                context={"active_roles": {"tracker": {"enabled": True}}, "tickets": [closed_ticket]},
            )
        )
        self._assert_allow(
            self._guard(
                app,
                "slot_edit",
                args={"path": "src/app.py"},
                context={"active_roles": {"tracker": {"enabled": False}}, "branch": "feat/no-ticket"},
            )
        )
        self.assertEqual(calls, [])

    def test_guard_pre_edit_gate_and_sub_5ms_state_dir_cache(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sd = Path(tmp) / "state"
            calls: list[str] = []

            def open_transport(query: str, variables: dict) -> dict:
                calls.append(str(variables.get("id") or ""))
                return {
                    "data": {
                        "issue": {
                            "id": "u-42",
                            "identifier": "ENG-42",
                            "title": "Open",
                            "description": "",
                            "state": {"name": "In Progress", "type": "started"},
                            "parent": None,
                        }
                    }
                }

            app, _ = self._init_app(transport=open_transport, state_dir=sd)

            for tool in ("slot_edit", "slot_write", "write_file", "edit_file"):
                with self.subTest(missing_ref_tool=tool):
                    self._assert_deny(
                        self._guard(
                            app,
                            tool,
                            args={"path": "src/app.py"},
                            context={"workspace_id": "ws-1", "branch": "feat/no-ref", "task_id": ""},
                        )
                    )
            self._assert_deny(
                self._guard(
                    app,
                    "slot_edit",
                    tokens=["src/app.py"],
                    args=None,
                    context={"workspace_id": "ws-1", "branch": "feat/no-ref", "task_id": ""},
                )
            )
            self.assertEqual(calls, [])

            ctx_open = {
                "workspace_id": "ws-1",
                "branch": "feat/eng-42-guard",
                "task_id": "",
                "active_roles": {"tracker": {"enabled": True}},
            }
            self._assert_allow(self._guard(app, "slot_edit", args={"path": "src/a.py"}, context=ctx_open))
            self.assertEqual(len(calls), 1)

            fresh_app, _ = self._init_app(transport=open_transport, state_dir=sd)
            t0 = time.perf_counter()
            cached_res = self._guard(fresh_app, "write_file", args={"path": "src/b.py"}, context=ctx_open)
            elapsed_ms = (time.perf_counter() - t0) * 1000.0
            self._assert_allow(cached_res)
            self.assertEqual(len(calls), 1)
            self.assertLess(elapsed_ms, 5.0)

            for miss_ctx in (
                {**ctx_open, "workspace_id": "ws-2"},
                {**ctx_open, "branch": "feat/eng-42-other"},
            ):
                calls_before = len(calls)
                self._assert_allow(self._guard(fresh_app, "edit_file", args={"path": "src/c.py"}, context=miss_ctx))
                self.assertEqual(len(calls), calls_before + 1)

            closed_calls: list[str] = []

            def closed_transport(_query: str, variables: dict) -> dict:
                closed_calls.append(str(variables.get("id") or ""))
                return {
                    "data": {
                        "issue": {
                            "id": "u-77",
                            "identifier": "ENG-77",
                            "title": "Done",
                            "description": "",
                            "state": {"name": "Done", "type": "completed"},
                            "parent": None,
                        }
                    }
                }

            closed_app, _ = self._init_app(transport=closed_transport, state_dir=sd)
            closed_ctx = {"workspace_id": "ws-closed", "branch": "main", "task_id": "ENG-77"}
            self._assert_deny(self._guard(closed_app, "slot_write", args={"path": "src/x.py"}, context=closed_ctx))
            self._assert_deny(self._guard(closed_app, "slot_write", args={"path": "src/x.py"}, context=closed_ctx))
            self.assertEqual(len(closed_calls), 2)

            with mock.patch.dict(os.environ, {}, clear=True), mock.patch(
                "urllib.request.urlopen",
                side_effect=urllib.error.URLError("down"),
            ) as mocked_open:
                infra_app, _ = self._init_app(state_dir=sd, extra_env={"LINEAR_API_KEY": "lin_key"})
                infra_ctx = {"workspace_id": "ws-infra", "branch": "feat/eng-88-err", "task_id": ""}
                self._assert_deny(self._guard(infra_app, "slot_edit", args={"path": "src/x.py"}, context=infra_ctx))
                self._assert_deny(self._guard(infra_app, "slot_edit", args={"path": "src/x.py"}, context=infra_ctx))
                self.assertEqual(mocked_open.call_count, 2)


if __name__ == "__main__":
    unittest.main()
