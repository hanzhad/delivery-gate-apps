"""Unit and stdio contract tests for Phase 2B-1 apps (check-run, human-approval, executors)."""

from __future__ import annotations

import json
import subprocess
import sys
import unittest
from pathlib import Path
from typing import Any

REPO_ROOT = Path(__file__).resolve().parents[1]
for rel in ("shared", "apps/check-run", "apps/human-approval", "apps/executors"):
    path_str = str(REPO_ROOT / rel)
    if path_str not in sys.path:
        sys.path.insert(0, path_str)

import check_run  # noqa: E402
import executors_app  # noqa: E402
import human_approval  # noqa: E402
from shared.dg_proto import ProtoError  # noqa: E402

HEAD = "a" * 40
PREV = "b" * 40


def _rpc(entry: Path, requests: list[dict[str, Any]]) -> list[dict[str, Any]]:
    payload = "\n".join(json.dumps(r) for r in requests) + "\n"
    proc = subprocess.run(
        [sys.executable, "-B", str(entry), "--stdio"],
        input=payload,
        capture_output=True,
        text=True,
        encoding="utf-8",
        timeout=15,
        check=False,
    )
    if proc.returncode != 0:
        raise AssertionError(f"{entry.name} failed ({proc.returncode}): {proc.stderr}")
    return [json.loads(line) for line in proc.stdout.splitlines() if line.strip()]


class CheckRunTests(unittest.TestCase):
    def setUp(self) -> None:
        self.app = check_run.CheckRunApp()

    def test_health_and_bypass_marker(self) -> None:
        self.assertEqual(
            self.app.health({}),
            {
                "check_run": {
                    "registered": True,
                    "enabled": True,
                    "require_ci": False,
                    "require_lint": False,
                    "names": [],
                    "allow_commit_status": False,
                }
            },
        )
        self.assertEqual(
            self.app.format_rollup_bypass_marker({"head_sha": HEAD, "slice_count": 2}),
            {"marker": None},
        )

    def test_failing_conclusions_map_to_findings(self) -> None:
        for concl in ("failure", "timed_out", "action_required", "cancelled", "startup_failure", "stale"):
            res = self.app.evaluate({
                "pr": {"checks": [{"name": "ci", "status": "completed", "conclusion": concl}]},
                "context": {},
            })
            self.assertEqual(res["status"], "FINDINGS", concl)

    def test_pending_and_success_mapping_and_precedence(self) -> None:
        wait_res = self.app.evaluate({
            "pr": {"checks": [{"name": "ci", "status": "in_progress", "conclusion": None}]},
            "context": {},
        })
        self.assertEqual(wait_res["status"], "WAIT")

        empty_concl = self.app.evaluate({
            "pr": {"checks": [{"name": "ci", "status": "completed", "conclusion": ""}]},
            "context": {},
        })
        self.assertEqual(empty_concl["status"], "WAIT")

        both_res = self.app.evaluate({
            "pr": {
                "checks": [
                    {"name": "a", "status": "in_progress", "conclusion": None},
                    {"name": "b", "status": "completed", "conclusion": "failure"},
                ]
            },
            "context": {},
        })
        self.assertEqual(both_res["status"], "FINDINGS")

        clean_res = self.app.evaluate({
            "pr": {
                "checks": [
                    {"name": "a", "status": "completed", "conclusion": "success"},
                    {"name": "b", "status": "completed", "conclusion": "skipped"},
                ]
            },
            "context": {},
        })
        self.assertEqual(clean_res["status"], "CLEAN")

    def test_commit_status_and_lint_check_filtering(self) -> None:
        checks = [
            {"name": "legacy-status", "status": "completed", "conclusion": "failure", "is_commit_status": True},
            {"name": "build", "status": "completed", "conclusion": "success"},
            {"name": "lint", "status": "completed", "conclusion": "success"},
        ]
        res_ignored = self.app.evaluate({"pr": {"checks": checks}, "context": {"gates": {"allow_commit_status": False}}})
        self.assertEqual(res_ignored["status"], "CLEAN")

        res_allowed = self.app.evaluate({"pr": {"checks": checks}, "context": {"gates": {"allow_commit_status": True}}})
        self.assertEqual(res_allowed["status"], "FINDINGS")

        res_lint_ok = self.app.evaluate({
            "pr": {"checks": [{"name": "build", "status": "completed", "conclusion": "failure"}, checks[2]]},
            "context": {"options": {"lint_check": "LINT"}},
        })
        self.assertEqual(res_lint_ok["status"], "CLEAN")

        res_lint_missing = self.app.evaluate({
            "pr": {"checks": [checks[1]]},
            "context": {"gates": {"reviewers": [{"kind": "check-run", "lint_check": "ruff"}]}},
        })
        self.assertEqual(res_lint_missing["status"], "WAIT")

        res_step_hit = self.app.evaluate({
            "pr": {"checks": [{"name": "ci", "status": "completed", "conclusion": "success", "steps": [{"name": "ruff", "status": "completed", "conclusion": "failure"}]}]},
            "context": {"options": {"lint_check": "ruff"}},
        })
        self.assertEqual(res_step_hit["status"], "FINDINGS")

        res_nested_ctx = self.app.evaluate({
            "pr": {"checks": [{"name": "build", "status": "completed", "conclusion": "failure"}, checks[2]]},
            "context": {"options": {"options": {"lint_check": "lint"}}},
        })
        self.assertEqual(res_nested_ctx["status"], "CLEAN")

        res_nested_rev = self.app.evaluate({
            "pr": {"checks": [checks[1]]},
            "context": {"gates": {"reviewers": [{"kind": "check-run", "options": {"lint_check": "ruff"}}]}},
        })
        self.assertEqual(res_nested_rev["status"], "WAIT")


class HumanApprovalTests(unittest.TestCase):
    def setUp(self) -> None:
        self.app = human_approval.HumanApprovalApp()

    def test_health_and_bypass_marker(self) -> None:
        self.assertEqual(self.app.health({}), {"human_approval": {"registered": True, "enabled": True}})
        self.assertEqual(
            self.app.format_rollup_bypass_marker({"head_sha": HEAD, "slice_count": 2}),
            {"marker": None},
        )

    def test_filters_bots_self_and_body_markers(self) -> None:
        pr = {
            "author": "alice",
            "head_sha": HEAD,
            "reviews": [
                {"author": "alice", "state": "APPROVED", "commit_oid": HEAD},
                {"author": "dependabot[bot]", "state": "APPROVED", "commit_oid": HEAD},
                {"author": "ci-helper", "state": "APPROVED", "is_bot": True, "commit_oid": HEAD},
                {"author": "bob", "state": "APPROVED", "body": "<!-- auto-review: {} -->", "commit_oid": HEAD},
            ],
        }
        res = self.app.evaluate({
            "pr": pr,
            "context": {
                "head_sha": HEAD,
                "gates": {"reviewers": [{"kind": "human-approval", "exclude_body_markers": ["<!-- auto-review:"]}]},
            },
        })
        self.assertEqual(res["status"], "NEEDS_OWNER")
        self.assertEqual(res["reason"], "human approval required")

        # When ignore_bots=False (nested options shape), bot approval counts.
        res_bots = self.app.evaluate({
            "pr": {"author": "alice", "head_sha": HEAD, "reviews": [pr["reviews"][1]]},
            "context": {"head_sha": HEAD, "options": {"options": {"ignore_bots": False}}},
        })
        self.assertEqual(res_bots["status"], "CLEAN")

        # Nested options inside gates.reviewers also unwraps exclude_body_markers.
        res_nested_markers = self.app.evaluate({
            "pr": {"author": "alice", "head_sha": HEAD, "reviews": [pr["reviews"][3]]},
            "context": {
                "head_sha": HEAD,
                "gates": {"reviewers": [{"kind": "human-approval", "options": {"exclude_body_markers": ["<!-- auto-review:"]}}]},
            },
        })
        self.assertEqual(res_nested_markers["status"], "NEEDS_OWNER")

    def test_dedup_latest_per_author_and_changes_requested(self) -> None:
        pr = {
            "author": "alice",
            "head_sha": HEAD,
            "reviews": [
                {"author": "bob", "state": "CHANGES_REQUESTED", "commit_oid": PREV, "submitted_at": "2026-01-01T00:00:00Z"},
                {"author": "bob", "state": "APPROVED", "commit_oid": HEAD, "submitted_at": "2026-01-02T00:00:00Z"},
                {"author": "carol", "state": "CHANGES_REQUESTED", "commit_oid": HEAD, "submitted_at": "2026-01-02T01:00:00Z"},
            ],
        }
        res_findings = self.app.evaluate({"pr": pr, "context": {"head_sha": HEAD}})
        self.assertEqual(res_findings["status"], "FINDINGS")
        self.assertEqual(res_findings["finding_commits"], [HEAD, PREV])

        pr_resolved = {
            "author": "alice",
            "head_sha": HEAD,
            "reviews": [
                *pr["reviews"],
                {"author": "carol", "state": "COMMENTED", "commit_oid": HEAD, "submitted_at": "2026-01-02T02:00:00Z"},
            ],
        }
        # COMMENTED does not clear CHANGES_REQUESTED.
        self.assertEqual(self.app.evaluate({"pr": pr_resolved, "context": {"head_sha": HEAD}})["status"], "FINDINGS")

        pr_clean = {
            "author": "alice",
            "head_sha": HEAD,
            "reviews": [
                *pr["reviews"],
                {"author": "carol", "state": "APPROVED", "commit_oid": HEAD, "submitted_at": "2026-01-02T03:00:00Z"},
            ],
        }
        res_clean = self.app.evaluate({"pr": pr_clean, "context": {"head_sha": HEAD}})
        self.assertEqual(res_clean["status"], "CLEAN")

    def test_stale_and_empty_commit_oid_or_head_rejected(self) -> None:
        for oid, head in ((PREV, HEAD), ("", HEAD), (HEAD, ""), ("", "")):
            res = self.app.evaluate({
                "pr": {
                    "author": "alice",
                    "head_sha": head,
                    "reviews": [{"author": "bob", "state": "APPROVED", "commit_oid": oid}],
                },
                "context": {"head_sha": head},
            })
            self.assertEqual(res["status"], "NEEDS_OWNER", (oid, head))


class ExecutorsTests(unittest.TestCase):
    def setUp(self) -> None:
        self.app = executors_app.ExecutorsApp()

    def test_reviewer_evaluate_and_bypass_marker(self) -> None:
        self.assertEqual(
            self.app.format_rollup_bypass_marker({"head_sha": HEAD, "slice_count": 2}),
            {"marker": None},
        )
        # docs_only no longer bypasses inside executors (handled by path_rules in v3).
        self.assertEqual(
            self.app.evaluate({"pr": {"body": ""}, "context": {"docs_only": True}})["status"],
            "FINDINGS",
        )
        missing = self.app.evaluate({"pr": {"body": "Summary only"}, "context": {}})
        self.assertEqual(missing["status"], "FINDINGS")
        self.assertEqual(missing["reason"], "no EXECUTORS")

        empty = self.app.evaluate({"pr": {"body": "<!-- EXECUTORS:START -->   \n<!-- EXECUTORS:END -->"}, "context": {}})
        self.assertEqual(empty["status"], "FINDINGS")

        valid = self.app.evaluate({"pr": {"body": "<!-- EXECUTORS:START -->\n- dev\n<!-- EXECUTORS:END -->"}, "context": {}})
        self.assertEqual(valid["status"], "CLEAN")

    def test_hook_describe_and_run(self) -> None:
        desc = self.app.action_describe({})
        self.assertEqual(desc["actions"]["validate"]["read_only"], True)
        self.assertEqual(desc["actions"]["validate"]["mutating"], False)

        with self.assertRaises(ProtoError) as ctx:
            self.app.action_run({"action": "unknown", "event": {}})
        self.assertEqual(ctx.exception.code, "UNKNOWN_ACTION")

        self.assertEqual(self.app.action_run({"action": "validate", "event": {}})["decision"], "tighten")
        self.assertEqual(
            self.app.action_run({"action": "validate", "event": {"pr": {"body": ""}, "options": {"docs_only": True}}})["decision"],
            "tighten",
        )
        tight = self.app.action_run({"action": "validate", "event": {"pr": {"body": "no block"}}})
        self.assertEqual(tight["decision"], "tighten")
        self.assertEqual(tight["verdict"]["exit_code"], 3)
        self.assertEqual(tight["verdict"]["status"], "FIX_CONTRACT")
        self.assertEqual(tight["verdict"]["reason"], "no EXECUTORS")
        self.assertFalse(tight["verdict"]["allow_admin"])


class PresetAndStdioRoundtripTests(unittest.TestCase):
    def test_github_reviewers_preset(self) -> None:
        preset = json.loads((REPO_ROOT / "presets" / "github-reviewers" / "preset.json").read_text(encoding="utf-8"))
        self.assertEqual(preset["version"], 3)
        self.assertEqual(
            preset["apps"],
            {
                "ci": {"app": "check-run", "require_ci": True},
                "lint": {"app": "check-run", "require_lint": True},
                "human-approval": {},
            },
        )

    def test_stdio_roundtrips(self) -> None:
        exec_resps = _rpc(
            REPO_ROOT / "apps" / "executors" / "executors_app.py",
            [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "executors"}},
                {"api_version": 1, "id": 2, "method": "reviewer.evaluate", "params": {"pr": {"body": ""}, "context": {}}},
                {"api_version": 1, "id": 3, "method": "action.run", "params": {"action": "validate", "event": {"pr": {"body": ""}}}},
                {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
            ],
        )
        self.assertTrue(all(r["ok"] for r in exec_resps), exec_resps)
        self.assertEqual(exec_resps[0]["result"]["provides"], ["reviewer", "hooks"])
        self.assertEqual(exec_resps[1]["result"]["status"], "FINDINGS")
        self.assertEqual(exec_resps[2]["result"]["verdict"]["status"], "FIX_CONTRACT")
        self.assertTrue(exec_resps[3]["result"]["stopped"])

        chk_resps = _rpc(
            REPO_ROOT / "apps" / "check-run" / "check_run.py",
            [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "check-run"}},
                {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
                {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
            ],
        )
        self.assertEqual(chk_resps[1]["result"]["check_run"]["enabled"], True)

        ha_resps = _rpc(
            REPO_ROOT / "apps" / "human-approval" / "human_approval.py",
            [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "human-approval"}},
                {"api_version": 1, "id": 2, "method": "reviewer.health", "params": {}},
                {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
            ],
        )
        self.assertTrue(ha_resps[0]["result"].get("run_last"))
        self.assertEqual(ha_resps[1]["result"]["human_approval"]["enabled"], True)

        ar_resps = _rpc(
            REPO_ROOT / "apps" / "auto-review" / "auto_review.py",
            [
                {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "auto-review"}},
                {"api_version": 1, "id": 2, "method": "shutdown", "params": {}},
            ],
        )
        self.assertTrue(ar_resps[0]["result"].get("counts_toward_breaker"))


if __name__ == "__main__":
    unittest.main()
