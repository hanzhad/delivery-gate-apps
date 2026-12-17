"""Black-box acceptance tests for the task-spec app."""

from __future__ import annotations

import json
import subprocess
import sys
import unittest
from pathlib import Path
from typing import Any

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
ENTRY = _APP_DIR / "task_spec_app.py"

VALID_EN_SPEC = (
    "## Problem\n"
    "Fix validation gap in widget parsing.\n\n"
    "## Boundaries\n"
    "Only modify widget parser module.\n\n"
    "## Acceptance Criteria\n"
    "- [ ] Empty input raises ValueError\n"
)

PARENT_EPIC_BODY = (
    "## Problem\n"
    "Deliver end-to-end validation improvements.\n\n"
    "## Boundaries\n"
    "Do not change public CLI flags.\n\n"
    "## Acceptance Criteria\n"
    "- [ ] Parent epic checklist item\n"
)


def _rpc_stdio(requests: list[dict[str, Any]]) -> list[dict[str, Any]]:
    if not ENTRY.is_file():
        raise FileNotFoundError(f"missing entrypoint: {ENTRY}")
    proc = subprocess.run(
        [sys.executable, "-B", str(ENTRY), "--stdio"],
        cwd=_REPO_ROOT,
        input="\n".join(json.dumps(r) for r in requests) + "\n",
        capture_output=True,
        text=True,
        encoding="utf-8",
        timeout=20,
        check=False,
    )
    if proc.returncode != 0:
        raise AssertionError(
            f"{ENTRY.name} exited {proc.returncode}: stderr={proc.stderr!r}"
        )
    return [json.loads(line) for line in proc.stdout.splitlines() if line.strip()]


def _call_batch(
    calls: list[tuple[str, dict[str, Any]]],
    *,
    init_options: dict[str, Any] | None = None,
) -> list[dict[str, Any]]:
    init_params: dict[str, Any] = {"app": "task-spec"}
    if init_options is not None:
        init_params["config"] = {"options": dict(init_options)}
    frames: list[dict[str, Any]] = [
        {"api_version": 1, "id": 1, "method": "initialize", "params": init_params}
    ]
    for idx, (method, params) in enumerate(calls, start=2):
        frames.append({"api_version": 1, "id": idx, "method": method, "params": params})
    shut_id = len(calls) + 2
    frames.append({"api_version": 1, "id": shut_id, "method": "shutdown", "params": {}})
    resps = _rpc_stdio(frames)
    if len(resps) != len(frames):
        raise AssertionError(f"expected {len(frames)} responses, got {len(resps)}: {resps}")
    for resp in resps:
        if not resp.get("ok"):
            raise AssertionError(f"RPC error response: {resp}")
    return [resp["result"] for resp in resps[1:-1]]


def _eval_pr(
    body: str,
    *,
    context: dict[str, Any] | None = None,
    options: dict[str, Any] | None = None,
    init_options: dict[str, Any] | None = None,
) -> dict[str, Any]:
    ctx = dict(context or {})
    if options is not None:
        ctx["options"] = dict(options)
    return _call_batch(
        [("reviewer.evaluate", {"pr": {"body": body}, "context": ctx})],
        init_options=init_options,
    )[0]


def _guard_eval(
    tool_name: str,
    *,
    args: dict[str, Any] | None = None,
    tokens: list[str] | tuple[str, ...] = (),
    context: dict[str, Any] | None = None,
    options: dict[str, Any] | None = None,
    init_options: dict[str, Any] | None = None,
) -> dict[str, Any]:
    params: dict[str, Any] = {
        "tool_name": tool_name,
        "tokens": list(tokens),
        "args": args,
        "context": dict(context or {}),
    }
    if options is not None:
        params["options"] = dict(options)
    return _call_batch([("guard.eval", params)], init_options=init_options)[0]


def _ticket(
    key: str,
    body: str,
    *,
    state: str = "open",
    parent_body: str | None = None,
) -> dict[str, Any]:
    parent = (
        {"key": "EPIC-10", "title": "Epic", "body": parent_body, "state": "open"}
        if parent_body is not None
        else None
    )
    return {
        "key": key,
        "title": f"Task {key}",
        "body": body,
        "state": state,
        "parent": parent,
    }


class TestTaskSpecManifestAndProtocol(unittest.TestCase):
    def test_manifest_and_docs_contract(self) -> None:
        manifest_path = _APP_DIR / "app.json"
        self.assertTrue(manifest_path.is_file(), f"missing {manifest_path}")
        raw_manifest = manifest_path.read_bytes()
        self.assertNotIn(b"\r\n", raw_manifest, "app.json must use LF line endings")
        manifest = json.loads(raw_manifest.decode("utf-8"))

        self.assertEqual(manifest.get("schema"), 1)
        self.assertEqual(manifest.get("name"), "task-spec")
        self.assertEqual(manifest.get("api_version"), 1)
        self.assertEqual(manifest.get("kind"), "reviewer")
        self.assertEqual(manifest.get("provides"), ["reviewer", "guard"])
        self.assertIs(manifest.get("counts_toward_breaker"), False)
        self.assertEqual(manifest.get("env_allowlist"), [])
        self.assertEqual(manifest.get("env_prefixes"), [])
        for bad_key in ("extends", "dependencies", "requires_apps"):
            self.assertNotIn(bad_key, manifest)

        artifacts = manifest.get("artifacts")
        self.assertIsInstance(artifacts, dict)
        self.assertEqual(
            set(artifacts),
            {"windows-amd64", "linux-amd64", "darwin-arm64"},
        )
        for plat, entry in artifacts.items():
            with self.subTest(platform=plat):
                self.assertIsInstance(entry, dict)
                self.assertTrue(str(entry.get("url") or "").strip())
                self.assertRegex(str(entry.get("sha256") or ""), r"^[0-9a-f]{64}$")
                self.assertTrue(str(entry.get("entrypoint") or "").strip())

        agent = manifest.get("agent")
        self.assertIsInstance(agent, dict)
        self.assertTrue(str(agent.get("when_to_use") or "").strip())
        self.assertIsInstance(agent.get("prerequisites"), list)
        schema = agent.get("options_schema")
        self.assertIsInstance(schema, dict)
        props = schema.get("properties")
        self.assertIsInstance(props, dict)
        self.assertEqual(
            props.get("required_sections", {}).get("default"),
            ["problem", "boundaries", "acceptance_criteria"],
        )
        self.assertIs(props.get("inherit_from_epic", {}).get("default"), True)
        self.assertIs(props.get("enforce_boardless_subagents", {}).get("default"), True)
        self.assertIs(props.get("require_pr_spec_when_boardless", {}).get("default"), True)
        cfg_example = agent.get("config_example")
        self.assertIsInstance(cfg_example, dict)
        self.assertEqual(cfg_example.get("version"), 3)

        readme_path = _APP_DIR / "README.md"
        self.assertTrue(readme_path.is_file(), f"missing {readme_path}")
        self.assertTrue(readme_path.read_text(encoding="utf-8").strip())

        agents_path = _APP_DIR / "AGENTS.md"
        self.assertTrue(agents_path.is_file(), f"missing {agents_path}")
        agents_raw = agents_path.read_bytes()
        self.assertNotIn(b"\r\n", agents_raw, "AGENTS.md must use LF line endings")
        agents_text = agents_raw.decode("utf-8")
        self.assertTrue(agents_text.strip())
        self.assertNotIn("trigger: always_on", agents_text)
        self.assertNotIn("alwaysApply:", agents_text)

    def test_initialize_and_shutdown_over_stdio(self) -> None:
        resps = _rpc_stdio(
            [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "task-spec"}},
                {"api_version": 1, "id": 2, "method": "shutdown", "params": {}},
            ]
        )
        self.assertEqual(len(resps), 2, resps)
        self.assertTrue(all(r.get("ok") for r in resps), resps)
        init_res = resps[0]["result"]
        self.assertEqual(init_res.get("name"), "task-spec")
        self.assertEqual(init_res.get("provides"), ["reviewer", "guard"])
        self.assertFalse(bool(init_res.get("counts_toward_breaker", False)))
        self.assertIs(resps[1]["result"].get("stopped"), True)


class TestSectionParserAndOptions(unittest.TestCase):
    def test_heading_formats_and_en_ru_synonyms(self) -> None:
        cases = (
            (
                "markdown_en",
                "# Problem\nFix timeout.\n\n## Boundaries\nOnly retry logic.\n\n### Acceptance Criteria\n- [ ] ok\n",
            ),
            (
                "bold_colon_en",
                "**Goal:**\nAdd cache.\n\n**Non-Goals**\nNo schema changes.\n\nAcceptance Criteria:\n* Cache hits return stored value\n",
            ),
            (
                "colon_and_numbered_ru",
                "## Проблема\nОшибка при пустом списке.\n\nОграничения:\nМенять только модуль разбора.\n\n## Критерии приемки\n1. Пустой список возвращает ошибку\n",
            ),
            (
                "bold_ru_yo",
                "**Назначение:**\nДобавить фильтр.\n\n**Ограничения:**\nБез правки API.\n\n**Критерии приёмки:**\n- [x] Фильтр покрыт тестами\n",
            ),
            (
                "mixed_en_ru",
                "Problem Statement:\nPrevent duplicate writes.\n\nNon Goals:\nDo not alter exports.\n\n## Критерии приемки\n- Повторная запись отклоняется\n",
            ),
        )
        results = _call_batch(
            [("reviewer.evaluate", {"pr": {"body": body}, "context": {}}) for _, body in cases]
        )
        for (label, _), res in zip(cases, results):
            with self.subTest(case=label):
                self.assertEqual(res.get("status"), "CLEAN", res)

    def test_ignores_fenced_blocks_and_rejects_placeholders_and_empty_ac(self) -> None:
        invalid_cases = (
            (
                "all_inside_fenced_code_block",
                "```markdown\n## Problem\nReal text\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ] ok\n```\n",
            ),
            (
                "ac_inside_fenced_code_block",
                "## Problem\nReal text\n\n## Boundaries\nReal scope\n\n```markdown\n## Acceptance Criteria\n- [ ] ok\n```\n",
            ),
            (
                "placeholder_tbd_problem",
                "## Problem\nTBD\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ] ok\n",
            ),
            (
                "placeholder_todo_boundaries",
                "## Problem\nReal text\n\n## Boundaries\nTODO\n\n## Acceptance Criteria\n- [ ] ok\n",
            ),
            (
                "placeholder_na_problem",
                "## Problem\nN/A\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ] ok\n",
            ),
            (
                "placeholder_ellipsis_boundaries",
                "## Problem\nReal text\n\n## Boundaries\n...\n\n## Acceptance Criteria\n- [ ] ok\n",
            ),
            (
                "html_comment_only_problem",
                "## Problem\n<!-- fill later -->\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ] ok\n",
            ),
            (
                "ac_prose_without_list_item",
                "## Problem\nReal text\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\nEverything passes cleanly.\n",
            ),
            (
                "ac_empty_checkbox_item",
                "## Problem\nReal text\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- [ ]   \n",
            ),
            (
                "ac_placeholder_list_item",
                "## Problem\nReal text\n\n## Boundaries\nReal scope\n\n## Acceptance Criteria\n- TBD\n",
            ),
            (
                "missing_boundaries",
                "## Problem\nReal text\n\n## Acceptance Criteria\n- [ ] ok\n",
            ),
        )
        results = _call_batch(
            [("reviewer.evaluate", {"pr": {"body": body}, "context": {}}) for _, body in invalid_cases]
        )
        for (label, _), res in zip(invalid_cases, results):
            with self.subTest(case=label):
                self.assertEqual(res.get("status"), "FINDINGS", res)
                self.assertNotEqual(res.get("status"), "FIX_FINDINGS")

    def test_required_sections_override(self) -> None:
        custom_opts = {"required_sections": ["goal", "rollout_plan"]}
        valid_custom = "## Goal\nShip parser.\n\n## Rollout Plan\nRoll out behind flag.\n"
        missing_custom = VALID_EN_SPEC

        for mode in ("context_options", "init_options"):
            with self.subTest(mode=mode):
                ok_res = _eval_pr(
                    valid_custom,
                    options=custom_opts if mode == "context_options" else None,
                    init_options=custom_opts if mode == "init_options" else None,
                )
                self.assertEqual(ok_res.get("status"), "CLEAN", ok_res)

                bad_res = _eval_pr(
                    missing_custom,
                    options=custom_opts if mode == "context_options" else None,
                    init_options=custom_opts if mode == "init_options" else None,
                )
                self.assertEqual(bad_res.get("status"), "FINDINGS", bad_res)


class TestEpicInheritance(unittest.TestCase):
    def test_epic_inherits_problem_and_boundaries_only_never_acceptance_criteria(self) -> None:
        sub_ac_only = "## Acceptance Criteria\n- [ ] Subtask check passes\n"
        sub_prob_and_ac = (
            "## Problem\nSubtask problem.\n\n## Acceptance Criteria\n- [ ] Subtask check passes\n"
        )
        sub_missing_ac = "## Problem\nSubtask problem.\n\n## Boundaries\nSubtask scope.\n"

        # inherit_from_epic=True (default): inherits missing problem/boundaries from parent.
        for label, body in (("ac_only", sub_ac_only), ("prob_and_ac", sub_prob_and_ac)):
            tkt = _ticket("TASK-1", body, parent_body=PARENT_EPIC_BODY)
            ctx = {"active_roles": {"tracker": {"enabled": True}}, "tickets": [tkt]}
            with self.subTest(inherit=True, case=label):
                rev = _eval_pr("", context=ctx)
                self.assertEqual(rev.get("status"), "CLEAN", rev)
                grd = _guard_eval("slot_edit", args={"path": "src/a.py"}, context=ctx)
                self.assertEqual((grd.get("decision") or {}).get("action"), "allow", grd)

        # acceptance_criteria is NEVER inherited from parent epic.
        no_ac_tkt = _ticket("TASK-2", sub_missing_ac, parent_body=PARENT_EPIC_BODY)
        no_ac_ctx = {"active_roles": {"tracker": {"enabled": True}}, "tickets": [no_ac_tkt]}
        rev_no_ac = _eval_pr("", context=no_ac_ctx)
        self.assertEqual(rev_no_ac.get("status"), "FINDINGS", rev_no_ac)
        grd_no_ac = _guard_eval("slot_edit", args={"path": "src/a.py"}, context=no_ac_ctx)
        self.assertEqual((grd_no_ac.get("decision") or {}).get("action"), "deny", grd_no_ac)

        # inherit_from_epic=False: missing problem/boundaries on subtask fails even with parent epic.
        no_inherit_opts = {"inherit_from_epic": False}
        sub_tkt = _ticket("TASK-3", sub_ac_only, parent_body=PARENT_EPIC_BODY)
        sub_ctx = {"active_roles": {"tracker": {"enabled": True}}, "tickets": [sub_tkt]}
        rev_no_inh = _eval_pr("", context=sub_ctx, options=no_inherit_opts)
        self.assertEqual(rev_no_inh.get("status"), "FINDINGS", rev_no_inh)
        grd_no_inh = _guard_eval(
            "slot_edit",
            args={"path": "src/a.py"},
            context=sub_ctx,
            options=no_inherit_opts,
        )
        self.assertEqual((grd_no_inh.get("decision") or {}).get("action"), "deny", grd_no_inh)

        # inherit_from_epic=False passes when subtask has all required sections itself.
        full_tkt = _ticket("TASK-4", VALID_EN_SPEC, parent_body=PARENT_EPIC_BODY)
        full_ctx = {"active_roles": {"tracker": {"enabled": True}}, "tickets": [full_tkt]}
        rev_full = _eval_pr("", context=full_ctx, options=no_inherit_opts)
        self.assertEqual(rev_full.get("status"), "CLEAN", rev_full)


class TestBoardlessMode(unittest.TestCase):
    def test_boardless_guard_subagent_swarm_and_file_edits(self) -> None:
        boardless_contexts = (
            ("absent_roles", {}),
            ("tracker_disabled", {"active_roles": {"tracker": {"enabled": False}}, "tickets": []}),
        )
        for ctx_label, ctx in boardless_contexts:
            with self.subTest(context=ctx_label):
                # invoke_subagent checks Prompt and prompt.
                for key in ("Prompt", "prompt"):
                    deny_sub = _guard_eval(
                        "invoke_subagent",
                        args={"TypeName": "self", "Role": "Worker", key: "Implement feature X"},
                        context=ctx,
                    )
                    self.assertEqual((deny_sub.get("decision") or {}).get("action"), "deny", deny_sub)

                    allow_sub = _guard_eval(
                        "invoke_subagent",
                        args={"TypeName": "self", "Role": "Worker", key: VALID_EN_SPEC},
                        context=ctx,
                    )
                    self.assertEqual((allow_sub.get("decision") or {}).get("action"), "allow", allow_sub)

                # swarm(action="add", brief=...) is checked; swarm(action="status") is allowed.
                deny_swarm = _guard_eval(
                    "swarm",
                    args={"action": "add", "brief": "Fix parser bug"},
                    context=ctx,
                )
                self.assertEqual((deny_swarm.get("decision") or {}).get("action"), "deny", deny_swarm)

                allow_swarm = _guard_eval(
                    "swarm",
                    args={"action": "add", "brief": VALID_EN_SPEC},
                    context=ctx,
                )
                self.assertEqual((allow_swarm.get("decision") or {}).get("action"), "allow", allow_swarm)

                status_swarm = _guard_eval(
                    "swarm",
                    args={"action": "status"},
                    context=ctx,
                )
                self.assertEqual((status_swarm.get("decision") or {}).get("action"), "allow", status_swarm)

                # File edits are allowed in boardless mode.
                for tool in ("slot_edit", "slot_write", "write_file", "edit_file"):
                    edit_res = _guard_eval(tool, args={"path": "src/a.py"}, context=ctx)
                    self.assertEqual((edit_res.get("decision") or {}).get("action"), "allow", edit_res)

        # enforce_boardless_subagents=False disables the subagent/swarm guard check.
        off_opts = {"enforce_boardless_subagents": False}
        self.assertEqual(
            (_guard_eval("invoke_subagent", args={"Prompt": "short"}, options=off_opts).get("decision") or {}).get("action"),
            "allow",
        )
        self.assertEqual(
            (_guard_eval("swarm", args={"action": "add", "brief": "short"}, options=off_opts).get("decision") or {}).get("action"),
            "allow",
        )

    def test_boardless_reviewer_evaluate_pr_body(self) -> None:
        ctx = {"active_roles": {"tracker": {"enabled": False}}, "tickets": []}
        bad = _eval_pr("Just a summary without sections.", context=ctx)
        self.assertEqual(bad.get("status"), "FINDINGS", bad)
        self.assertNotEqual(bad.get("status"), "FIX_FINDINGS")

        good = _eval_pr(VALID_EN_SPEC, context=ctx)
        self.assertEqual(good.get("status"), "CLEAN", good)

        off = _eval_pr("", context=ctx, options={"require_pr_spec_when_boardless": False})
        self.assertEqual(off.get("status"), "CLEAN", off)


class TestBoardMode(unittest.TestCase):
    def test_board_guard_file_edits_both_arg_shapes(self) -> None:
        open_valid = _ticket("TASK-10", VALID_EN_SPEC, state="open")
        closed_valid = _ticket("TASK-11", VALID_EN_SPEC, state="closed")
        open_invalid = _ticket("TASK-12", "## Problem\nTBD\n", state="open")
        open_epic_sub = _ticket(
            "TASK-13",
            "## Acceptance Criteria\n- [ ] ok\n",
            state="open",
            parent_body=PARENT_EPIC_BODY,
        )

        tracker_on = {"tracker": {"enabled": True}}
        scenarios = (
            ("tracker_enabled_empty_tickets", {"active_roles": tracker_on, "tickets": []}, "deny"),
            ("tracker_enabled_closed_ticket", {"active_roles": tracker_on, "tickets": [closed_valid]}, "deny"),
            ("tracker_enabled_invalid_ticket", {"active_roles": tracker_on, "tickets": [open_invalid]}, "deny"),
            ("tracker_enabled_valid_ticket", {"active_roles": tracker_on, "tickets": [open_valid]}, "allow"),
            ("tracker_enabled_epic_inherit", {"active_roles": tracker_on, "tickets": [open_epic_sub]}, "allow"),
            ("non_empty_invalid_tickets_triggers_board", {"active_roles": {}, "tickets": [open_invalid]}, "deny"),
            ("non_empty_valid_tickets_triggers_board", {"active_roles": {}, "tickets": [open_valid]}, "allow"),
        )

        edit_tools = ("slot_edit", "slot_write", "write_file", "edit_file")
        calls: list[tuple[str, dict[str, Any]]] = []
        meta: list[tuple[str, str, str, str]] = []
        for scen_name, ctx, expected in scenarios:
            for tool in edit_tools:
                for shape_name, args, tokens in (
                    ("args_dict", {"path": "src/a.py"}, []),
                    ("args_none", None, ["src/a.py"]),
                ):
                    calls.append(
                        (
                            "guard.eval",
                            {"tool_name": tool, "args": args, "tokens": tokens, "context": ctx},
                        )
                    )
                    meta.append((scen_name, tool, shape_name, expected))

        results = _call_batch(calls)
        for (scen_name, tool, shape_name, expected), res in zip(meta, results):
            with self.subTest(scenario=scen_name, tool=tool, shape=shape_name):
                action = (res.get("decision") or {}).get("action")
                self.assertEqual(action, expected, res)

        # Non-mutating tools stay allowed in board mode even when tickets are empty.
        ro = _guard_eval(
            "read_file",
            args={"path": "README.md"},
            context={"active_roles": tracker_on, "tickets": []},
        )
        self.assertEqual((ro.get("decision") or {}).get("action"), "allow", ro)

    def test_board_reviewer_evaluate_validates_tickets(self) -> None:
        open_valid = _ticket("TASK-20", VALID_EN_SPEC, state="open")
        open_invalid = _ticket("TASK-21", "## Problem\nMissing rest\n", state="open")
        open_epic_sub = _ticket(
            "TASK-22",
            "## Acceptance Criteria\n- [ ] ok\n",
            state="open",
            parent_body=PARENT_EPIC_BODY,
        )
        tracker_on = {"tracker": {"enabled": True}}

        cases = (
            ("tracker_on_empty_tickets", "", {"active_roles": tracker_on, "tickets": []}, "FINDINGS"),
            ("tracker_on_invalid_ticket", VALID_EN_SPEC, {"active_roles": tracker_on, "tickets": [open_invalid]}, "FINDINGS"),
            ("tracker_on_valid_ticket", "", {"active_roles": tracker_on, "tickets": [open_valid]}, "CLEAN"),
            ("tracker_on_epic_inherit", "", {"active_roles": tracker_on, "tickets": [open_epic_sub]}, "CLEAN"),
            ("non_empty_invalid_tickets_board", VALID_EN_SPEC, {"active_roles": {}, "tickets": [open_invalid]}, "FINDINGS"),
            ("non_empty_valid_tickets_board", "", {"active_roles": {}, "tickets": [open_valid]}, "CLEAN"),
        )
        results = _call_batch(
            [("reviewer.evaluate", {"pr": {"body": pr_body}, "context": ctx}) for _, pr_body, ctx, _ in cases]
        )
        for (label, _, _, expected), res in zip(cases, results):
            with self.subTest(case=label):
                self.assertEqual(res.get("status"), expected, res)
                self.assertNotEqual(res.get("status"), "FIX_FINDINGS")

    def test_board_open_ticket_state_parity_unknown_omitted_and_closed(self) -> None:
        unknown_valid = _ticket("TASK-30", VALID_EN_SPEC, state="unknown")
        omitted_valid = {"key": "TASK-31", "title": "Task TASK-31", "body": VALID_EN_SPEC}
        closed_valid = _ticket("TASK-32", VALID_EN_SPEC, state="closed")
        tracker_on = {"tracker": {"enabled": True}}

        for label, tkt, exp_rev, exp_guard in (
            ("state_unknown", unknown_valid, "CLEAN", "allow"),
            ("state_omitted", omitted_valid, "CLEAN", "allow"),
            ("state_closed", closed_valid, "FINDINGS", "deny"),
        ):
            ctx = {"active_roles": tracker_on, "tickets": [tkt]}
            with self.subTest(case=label):
                rev = _eval_pr("", context=ctx)
                self.assertEqual(rev.get("status"), exp_rev, rev)
                grd = _guard_eval("slot_edit", args={"path": "src/a.py"}, context=ctx)
                self.assertEqual((grd.get("decision") or {}).get("action"), exp_guard, grd)


if __name__ == "__main__":
    unittest.main()
