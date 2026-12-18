"""Whole-catalog app segregation, env_allowlist, BLOCKED_INFRA, and AGENTS.md barrier tests."""

from __future__ import annotations

import ast
import importlib.util
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
import urllib.error
from pathlib import Path
from typing import Any, Callable
from unittest import mock

REPO_ROOT = Path(__file__).resolve().parents[1]
APPS_DIR = REPO_ROOT / "apps"
EXPECTED_APPS: tuple[str, ...] = (
    "agent-devcontainers-orchestrator",
    "antigravity",
    "auto-review",
    "check-run",
    "claude-code",
    "cursor",
    "diff-budget",
    "downstream-remind",
    "executors",
    "github",
    "github-issues",
    "human-approval",
    "linear",
    "local-worktree",
    "pr-auto-assign",
    "pr-policy",
    "self-review",
    "starter",
    "task-spec",
    "test-writer",
)
APP_META: dict[str, tuple[str, str]] = {
    "agent-devcontainers-orchestrator": ("agent_devcontainers_orchestrator.py", "AgentDevcontainersOrchestratorApp"),
    "antigravity": ("antigravity_app.py", "AntigravityApp"),
    "auto-review": ("auto_review.py", "AutoReviewApp"),
    "check-run": ("check_run.py", "CheckRunApp"),
    "claude-code": ("claude_code_app.py", "ClaudeCodeApp"),
    "cursor": ("cursor_app.py", "CursorApp"),
    "diff-budget": ("diff_budget_app.py", "DiffBudgetApp"),
    "downstream-remind": ("main.go", ""),
    "executors": ("executors_app.py", "ExecutorsApp"),
    "github": ("github_app.py", "GitHubApp"),
    "github-issues": ("github_issues_app.py", "GitHubIssuesApp"),
    "human-approval": ("human_approval.py", "HumanApprovalApp"),
    "linear": ("linear_app.py", "LinearApp"),
    "local-worktree": ("local_worktree.py", "LocalWorktreeApp"),
    "pr-auto-assign": ("pr_auto_assign.py", "PrAutoAssignApp"),
    "pr-policy": ("pr_policy_app.py", "PrPolicyApp"),
    "self-review": ("self_review.py", "SelfReviewApp"),
    "starter": ("starter.py", "StarterApp"),
    "task-spec": ("task_spec_app.py", "TaskSpecApp"),
    "test-writer": ("test_writer.py", "TestWriterApp"),
}
OS_BASE_ENV = frozenset({"PATH", "PATHEXT", "HOME", "DELIVERY_GATE_HOME", "PR_GATE_STATE_DIR"})
FORBIDDEN_IMPORTS = ("core", "runtime", "adapters")
FORBIDDEN_MANIFEST_KEYS = ("extends", "dependencies", "requires_apps")
URL_REPO_RE = re.compile(r"https://github\.com/hanzhad/[^\s\"')]+")
VALID_REVIEWER_STATUSES = frozenset(
    {"CLEAN", "WAIT", "FINDINGS", "REFUSED_SIZE", "NEEDS_OWNER", "READY_NO_MERGE", "CIRCUIT_BREAKER", "BLOCKED_INFRA"}
)
_SHA = "a" * 40


def _load_module(app_name: str, rel_py: str) -> Any:
    path = APPS_DIR / app_name / rel_py
    mod_name = f"_seg_{app_name.replace('-', '_')}_{Path(rel_py).stem}"
    spec = importlib.util.spec_from_file_location(mod_name, path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"cannot load {path}")
    mod = importlib.util.module_from_spec(spec)
    sys.modules[mod_name] = mod
    spec.loader.exec_module(mod)
    return mod


def _init_app(app_name: str, config: dict[str, Any] | None = None, env: dict[str, str] | None = None, **kwargs: Any) -> tuple[Any, Any]:
    rel_py, cls_name = APP_META[app_name]
    mod = _load_module(app_name, rel_py)
    app = getattr(mod, cls_name)(**kwargs)
    _call(app, "initialize", {"app": app_name, "config": config or {}, "env": env or {}})
    return mod, app


def _call(app: Any, method: str, params: dict[str, Any]) -> dict[str, Any]:
    resp, _ = app.handle_frame({"api_version": 1, "id": 1, "method": method, "params": params})
    if not resp.get("ok"):
        raise AssertionError(f"{method} failed: {resp}")
    return resp["result"]


def _call_err(app: Any, method: str, params: dict[str, Any]) -> dict[str, Any]:
    resp, _ = app.handle_frame({"api_version": 1, "id": 1, "method": method, "params": params})
    if resp.get("ok"):
        raise AssertionError(f"expected error for {method}, got {resp}")
    return resp["error"]


def _manifest(app_name: str) -> dict[str, Any]:
    return json.loads((APPS_DIR / app_name / "app.json").read_text(encoding="utf-8"))


def _rpc_stdio(cwd: Path, entry: Path, requests: list[dict[str, Any]]) -> list[dict[str, Any]]:
    cmd = (
        ["go", "run", f"./apps/{entry.parent.name}", "--stdio"]
        if entry.suffix == ".go"
        else [sys.executable, "-B", str(entry), "--stdio"]
    )
    proc = subprocess.run(
        cmd,
        cwd=cwd,
        input="\n".join(json.dumps(r) for r in requests) + "\n",
        capture_output=True,
        text=True,
        encoding="utf-8",
        timeout=30,
        check=False,
    )
    if proc.returncode != 0:
        raise AssertionError(f"{entry.name} exited {proc.returncode}: stderr={proc.stderr!r}")
    return [json.loads(line) for line in proc.stdout.splitlines() if line.strip()]


def _serve_with_host(app: Any, method: str, params: dict[str, Any], host_cb: Callable[[str, dict[str, Any]], Any]) -> dict[str, Any]:
    frames = [
        {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": app.name}},
        {"api_version": 1, "id": 2, "method": method, "params": params},
        {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
    ]

    class _Stream:
        def __init__(self) -> None:
            self.reqs = list(frames)
            self.resps: list[dict[str, Any]] = []
            self.pending: list[str] = []

        def readline(self) -> str:
            if self.pending:
                return self.pending.pop(0)
            return json.dumps(self.reqs.pop(0)) + "\n" if self.reqs else ""

        def write(self, raw: str) -> int:
            msg = json.loads(raw)
            if "method" in msg:
                try:
                    reply = {"api_version": 1, "id": msg["id"], "ok": True, "result": host_cb(msg["method"], msg.get("params") or {})}
                except Exception as exc:  # noqa: BLE001
                    reply = {"api_version": 1, "id": msg["id"], "ok": False, "error": {"code": getattr(exc, "code", "BLOCKED_INFRA"), "message": str(exc)}}
                self.pending.append(json.dumps(reply) + "\n")
            else:
                self.resps.append(msg)
            return len(raw)

        def flush(self) -> None:
            return None

    stream = _Stream()
    app._in_stream = stream
    app._out_stream = stream
    try:
        while raw_line := stream.readline():
            resp, should_exit = app.handle_line(raw_line)
            if resp is not None:
                stream.write(json.dumps(resp) + "\n")
            if should_exit:
                break
    finally:
        app._in_stream = None
        app._out_stream = None
    return stream.resps[1]


def _init_git_repo(repo: Path) -> None:
    for cmd in (["init", "-b", "main"], ["config", "user.email", "test@example.com"], ["config", "user.name", "Test User"]):
        subprocess.run(["git", "-C", str(repo), *cmd], check=True, capture_output=True)
    (repo / "a.txt").write_text("hi\n", encoding="utf-8")
    subprocess.run(["git", "-C", str(repo), "add", "a.txt"], check=True, capture_output=True)
    subprocess.run(["git", "-C", str(repo), "commit", "-m", "init"], check=True, capture_output=True)


class TestAppStandaloneIsolation(unittest.TestCase):
    def test_every_app_has_tests_and_no_foreign_imports(self) -> None:
        actual = tuple(sorted(p.name for p in APPS_DIR.iterdir() if p.is_dir()))
        self.assertEqual(actual, EXPECTED_APPS)
        other_stems = {Path(v[0]).stem for v in APP_META.values()}
        for name in EXPECTED_APPS:
            app_dir = APPS_DIR / name
            if APP_META[name][0].endswith(".go"):
                self.assertTrue(sorted(app_dir.glob("*_test.go")), f"{name} missing *_test.go")
            else:
                self.assertTrue(sorted((app_dir / "tests").glob("test_*.py")), f"{name} missing tests/test_*.py")
            disallowed = set(FORBIDDEN_IMPORTS) | (other_stems - {Path(APP_META[name][0]).stem})
            for py_file in sorted(app_dir.rglob("*.py")):
                tree = ast.parse(py_file.read_text(encoding="utf-8"), filename=str(py_file))
                for node in ast.walk(tree):
                    if isinstance(node, ast.Import):
                        for alias in node.names:
                            self.assertNotIn(alias.name.split(".", 1)[0], disallowed, f"{py_file}: imports {alias.name}")
                    elif isinstance(node, ast.ImportFrom) and node.module:
                        top = node.module.split(".", 1)[0]
                        self.assertNotIn(top, disallowed, f"{py_file}: imports from {node.module}")
                        if top == "apps" and len(parts := node.module.split(".")) > 1:
                            self.assertEqual(parts[1], name.replace("-", "_"), f"{py_file}: imports sibling app {node.module}")

    def test_every_app_passes_isolated_tests_and_stdio_without_siblings(self) -> None:
        for name in EXPECTED_APPS:
            with self.subTest(app=name), tempfile.TemporaryDirectory() as tmp:
                iso = Path(tmp)
                is_go = APP_META[name][0].endswith(".go")
                shutil.copytree(APPS_DIR / name, iso / "apps" / name)
                if is_go:
                    shutil.copy2(REPO_ROOT / "go.mod", iso / "go.mod")
                    shutil.copytree(REPO_ROOT / "internal" / "sdk", iso / "internal" / "sdk")
                    test_cmd = ["go", "test", f"./apps/{name}/..."]
                else:
                    shutil.copytree(REPO_ROOT / "shared", iso / "shared")
                    test_cmd = [sys.executable, "-m", "unittest", "discover", "-s", f"apps/{name}/tests"]
                proc = subprocess.run(
                    test_cmd,
                    cwd=iso,
                    capture_output=True,
                    text=True,
                    encoding="utf-8",
                    timeout=30,
                    check=False,
                )
                self.assertEqual(proc.returncode, 0, f"{name} isolated tests failed:\n{proc.stdout}\n{proc.stderr}")

                role_calls: dict[str, tuple[str, dict[str, Any]]] = {
                    "agent-devcontainers-orchestrator": ("workspace.resolve_project_root", {"raw_path": "/projects/demo"}),
                    "antigravity": ("harness.check", {"target_dir": str(iso / "ag"), "delivery_gate_bin": "delivery-gate"}),
                    "auto-review": ("reviewer.format_rollup_bypass_marker", {"head_sha": _SHA, "slice_count": 2}),
                    "check-run": ("reviewer.evaluate", {"pr": {"checks": [{"name": "ci", "status": "completed", "conclusion": "success"}]}, "context": {}}),
                    "claude-code": ("harness.check", {"target_dir": str(iso / "cc"), "delivery_gate_bin": "delivery-gate"}),
                    "cursor": ("harness.check", {"target_dir": str(iso / "cu"), "delivery_gate_bin": "delivery-gate"}),
                    "diff-budget": ("action.run", {"action": "check", "diff_text": "--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+x = 1\n"}),
                    "downstream-remind": ("action.run", {"action": "remind", "event": {"changed_files": ["api/v1.json"], "options": {"when_any_files_match": ["api/**"], "message": "check dependents"}}}),
                    "executors": ("action.describe", {}),
                    "github": ("guard.eval", {"tokens": ["gh", "pr", "merge"], "tool_name": "run_command"}),
                    "github-issues": ("tracker.extract_refs", {"text": "Fixes acme/demo#12", "options": {"repos": ["acme/demo"]}}),
                    "human-approval": ("reviewer.evaluate", {"pr": {"author": "alice", "head_sha": _SHA, "reviews": [{"author": "bob", "state": "APPROVED", "commit_oid": _SHA}]}, "context": {"head_sha": _SHA}}),
                    "linear": ("tracker.extract_refs", {"text": "Fixes ENG-42", "options": {"teams": ["ENG"]}}),
                    "local-worktree": ("workspace.resolve_project_root", {"raw_path": "."}),
                    "pr-auto-assign": ("action.run", {"action": "assign", "event": {"read_only": True}}),
                    "pr-policy": ("reviewer.evaluate", {"pr": {"body": "ok", "base_ref": "main", "head_ref": "feat/x", "labels": [], "changed_files": []}, "context": {"finding_commits": []}}),
                    "self-review": ("action.run", {"action": "run", "event": {"options": {"require_clean": True}}, "diff_text": "--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+x = 1\n"}),
                    "starter": ("action.describe", {}),
                    "task-spec": ("reviewer.evaluate", {"pr": {"body": "## Problem\nFix bug.\n\n## Boundaries\nOnly parser.\n\n## Acceptance Criteria\n- [ ] ok\n"}, "context": {}}),
                    "test-writer": ("guard.eval", {"tool_name": "slot_edit", "args": {"path": "tests/test_a.py"}, "context": {}}),
                }
                method, params = role_calls[name]
                resps = _rpc_stdio(
                    iso,
                    iso / "apps" / name / APP_META[name][0],
                    [
                        {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": name}},
                        {"api_version": 1, "id": 2, "method": method, "params": params},
                        {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
                    ],
                )
                self.assertEqual(len(resps), 3, name)
                self.assertTrue(all(r.get("ok") for r in resps), (name, resps))
                self.assertEqual(resps[0]["result"]["name"], name)
                self.assertEqual(resps[0]["result"]["provides"], _manifest(name)["provides"])
                self.assertEqual(resps[2]["result"]["stopped"], True)


class TestCrossAppAndForeignDomainSegregation(unittest.TestCase):
    def test_manifests_forbid_inheritance_keys(self) -> None:
        for name in EXPECTED_APPS:
            mf = _manifest(name)
            for key in FORBIDDEN_MANIFEST_KEYS:
                self.assertNotIn(key, mf, f"{name}/app.json must not declare {key}")

    def test_zero_cross_app_or_foreign_domain_references(self) -> None:
        gql_cursor_re = re.compile(r"(?:\bendCursor\b|\"after\":\s*cursor|\bcursor\s*=\s*page_info\b|\bnot\s+cursor\b)")
        tw_non_prod_re = re.compile(r"\.github/\*\*")
        findings: list[str] = []
        for name in EXPECTED_APPS:
            app_dir = APPS_DIR / name
            others = [o for o in EXPECTED_APPS if o != name]
            targets: list[Path] = sorted(app_dir.glob("*.py")) + [p for p in sorted(app_dir.glob("*.go")) if not p.name.endswith("_test.go")] + [
                app_dir / "app.json", app_dir / "AGENTS.md", app_dir / "SKILL.md", app_dir / "README.md",
            ]
            if (app_dir / "bundle").is_dir():
                targets.extend(p for p in sorted((app_dir / "bundle").rglob("*")) if p.is_file() and p.suffix not in (".svg", ".png", ".pyc"))
            for path in targets:
                if not path.is_file():
                    continue
                rel = path.relative_to(REPO_ROOT).as_posix()
                for line_no, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
                    cleaned = URL_REPO_RE.sub("", line).replace("github.com/hanzhad/delivery-gate-apps/internal/sdk", "<SDK>").replace(f"github.com/hanzhad/delivery-gate-apps/apps/{name}/", "<SELF_PKG>/").replace(name, "<SELF>").replace(name.replace("-", "_"), "<SELF>")
                    if name == "linear":
                        cleaned = gql_cursor_re.sub("<GQL_CURSOR>", cleaned)
                    elif name == "test-writer":
                        cleaned = tw_non_prod_re.sub("<NON_PROD_GLOB>", cleaned)
                    for imp in ("from core", "import core", "from runtime", "import runtime", "from adapters", "import adapters"):
                        if re.search(rf"(?<![A-Za-z0-9_]){re.escape(imp)}(?![A-Za-z0-9_])", cleaned):
                            findings.append(f"{rel}:{line_no} contains {imp!r}: {line.strip()}")
                    for other in others:
                        if re.search(rf"(?<![A-Za-z0-9_-]){re.escape(other)}(?![A-Za-z0-9_-])", cleaned):
                            findings.append(f"{rel}:{line_no} mentions sibling app {other!r}: {line.strip()}")
                        other_u = other.replace("-", "_")
                        if other_u != other and re.search(rf"(?<![A-Za-z0-9_]){re.escape(other_u)}(?![A-Za-z0-9_])", cleaned):
                            findings.append(f"{rel}:{line_no} mentions sibling app {other_u!r}: {line.strip()}")
        self.assertEqual(findings, [], "Cross-app or core/runtime/adapters references found:\n" + "\n".join(findings))


class TestBlockedInfraVsInvalidFindingsSeparation(unittest.TestCase):
    def test_trackers_separate_blocked_infra_from_invalid(self) -> None:
        gh_mod = _load_module("github-issues", "github_issues_app.py")
        _, missing_gh = _init_app("github-issues", {"options": {"repos": ["acme/demo"]}}, runner=lambda _c, **_kw: (_ for _ in ()).throw(FileNotFoundError("gh")))
        self.assertEqual(_call(missing_gh, "tracker.health", {})["status"], "BLOCKED_INFRA")
        self.assertEqual(_call(missing_gh, "tracker.validate_open", {"key": "acme/demo#1"})["status"], "BLOCKED_INFRA")

        _, err_gh = _init_app("github-issues", {"options": {"repos": ["acme/demo"]}}, runner=lambda _c, **_kw: gh_mod.ExecResult(1, "", "HTTP 502 Bad Gateway"))
        self.assertEqual(_call(err_gh, "tracker.validate_open", {"key": "acme/demo#1"})["status"], "BLOCKED_INFRA")

        _, nf_gh = _init_app("github-issues", {"options": {"repos": ["acme/demo"]}}, runner=lambda _c, **_kw: gh_mod.ExecResult(1, "", "gh: Not Found (HTTP 404)"))
        self.assertEqual(_call(nf_gh, "tracker.validate_open", {"key": "acme/demo#999"})["status"], "INVALID")
        self.assertEqual(_call(nf_gh, "tracker.validate_open", {"key": "other/repo#1"})["status"], "INVALID")

        _, lin = _init_app("linear", {"options": {"teams": ["ENG"]}})
        with mock.patch.dict(os.environ, {"LINEAR_API_KEY": ""}, clear=False):
            self.assertEqual(_call(lin, "tracker.health", {})["status"], "BLOCKED_INFRA")
            self.assertEqual(_call(lin, "tracker.validate_open", {"key": "ENG-42"})["status"], "BLOCKED_INFRA")
        with mock.patch.dict(os.environ, {"LINEAR_API_KEY": "lin_api_test"}, clear=False):
            with mock.patch("urllib.request.urlopen", side_effect=urllib.error.URLError("down")):
                self.assertEqual(_call(lin, "tracker.validate_open", {"key": "ENG-42"})["status"], "BLOCKED_INFRA")
        _, lin_ok = _init_app("linear", {"options": {"teams": ["ENG"]}}, transport=lambda _q, _v: {"data": {"issue": None}})
        self.assertEqual(_call(lin_ok, "tracker.validate_open", {"key": "ENG-999"})["status"], "INVALID")
        self.assertEqual(_call(lin_ok, "tracker.validate_open", {"key": "OPS-1"})["status"], "INVALID")

    def test_reviewers_distinguish_blocked_infra_from_findings_and_policy_states(self) -> None:
        ar_mod = _load_module("auto-review", "auto_review.py")
        _, ar_down = _init_app("auto-review", {"repo": "acme/demo"}, runner=lambda _c: ar_mod.ExecResult(1, "", "daemon down"))
        self.assertEqual(_call(ar_down, "reviewer.evaluate", {"pr": {"head_sha": _SHA}, "context": {"repo": "acme/demo", "head_sha": _SHA}})["status"], "BLOCKED_INFRA")

        _, ar_ok = _init_app("auto-review", {"repo": "acme/demo"}, runner=lambda cmd: ar_mod.ExecResult(0, json.dumps({"acme/demo": {"enabled": True, "paused": False}} if "list" in cmd else {"tokens": [], "harnesses": {}}), ""))
        self.assertEqual(_call(ar_ok, "reviewer.evaluate", {"pr": {"author": "alice", "head_sha": _SHA, "comments": [{"author": "bot[bot]", "is_bot": True, "created_at": "2026-01-01T00:00:00Z", "body": f'<!-- auto-review: {{"sha":"{_SHA}","verdict":"findings"}} -->'}]}, "context": {"repo": "acme/demo", "head_sha": _SHA}})["status"], "FINDINGS")

        _, cr = _init_app("check-run", {"options": {"require_ci": True}})
        self.assertEqual(_call(cr, "reviewer.evaluate", {"pr": {"checks": [{"name": "ci", "status": "completed", "conclusion": "failure"}]}, "context": {}})["status"], "FINDINGS")

        _, db = _init_app("diff-budget", {"options": {"max_prod_lines": 1}})
        self.assertEqual(_call(db, "reviewer.evaluate", {"pr": {"changed_files": [{"path": "src/a.py", "additions": 2, "added_bytes": 10}]}, "context": {}})["status"], "REFUSED_SIZE")

        _, ex = _init_app("executors")
        self.assertEqual(_call(ex, "reviewer.evaluate", {"pr": {"body": "no block"}, "context": {}})["status"], "FINDINGS")

        _, ha = _init_app("human-approval")
        self.assertEqual(_call(ha, "reviewer.evaluate", {"pr": {"author": "alice", "head_sha": _SHA, "reviews": [{"author": "bob", "state": "CHANGES_REQUESTED", "commit_oid": _SHA}]}, "context": {"head_sha": _SHA}})["status"], "FINDINGS")

        _, pp = _init_app("pr-policy", {"options": {"protected_path_globs": [".github/workflows/**"]}})
        self.assertEqual(_call(pp, "reviewer.evaluate", {"pr": {"changed_files": [{"path": ".github/workflows/ci.yml"}], "labels": [], "body": "", "base_ref": "main"}, "context": {"finding_commits": []}})["status"], "NEEDS_OWNER")

        _, tw = _init_app("test-writer")
        self.assertEqual(_call(tw, "reviewer.evaluate", {"pr": {"commits": [{"sha": _SHA, "message": "feat: no tests"}], "head_sha": _SHA}, "context": {"head_sha": _SHA}})["status"], "FINDINGS")
        for st in ("FINDINGS", "REFUSED_SIZE", "NEEDS_OWNER", "BLOCKED_INFRA"):
            self.assertIn(st, VALID_REVIEWER_STATUSES)

    def test_hooks_separate_blocked_infra_exit7_from_fix_exit3(self) -> None:
        _, paa = _init_app("pr-auto-assign")
        resp = _serve_with_host(paa, "action.run", {"action": "assign", "event": {"repo": "acme/demo", "pr_number": 5, "options": {"assignees": ["alice"]}}}, lambda _m, _p: (_ for _ in ()).throw(RuntimeError("gh auth down")))
        self.assertEqual((resp["result"]["verdict"]["status"], resp["result"]["verdict"]["exit_code"]), ("BLOCKED_INFRA", 7))

        _, sr = _init_app("self-review")
        sr_res = _call(sr, "action.run", {"action": "run", "diff_text": "--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+breakpoint()\n"})
        self.assertEqual((sr_res["verdict"]["status"], sr_res["verdict"]["exit_code"]), ("FIX_FINDINGS", 3))

        _, st = _init_app("starter")
        st_res = _call(st, "action.run", {"action": "check", "options": {"forbidden_substrings": ["SECRET"], "require_clean": True}, "diff_text": "--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+SECRET = 1\n"})
        self.assertEqual((st_res["verdict"]["status"], st_res["verdict"]["exit_code"]), ("FIX_FINDINGS", 3))

        _, ex = _init_app("executors")
        ex_res = _call(ex, "action.run", {"action": "validate", "event": {"pr": {"body": "none"}}})
        self.assertEqual((ex_res["verdict"]["status"], ex_res["verdict"]["exit_code"]), ("FIX_CONTRACT", 3))

        _, db = _init_app("diff-budget", {"options": {"max_prod_lines": 1}})
        db_res = _call(db, "action.run", {"action": "check", "diff_text": "--- a/a.py\n+++ b/a.py\n@@ -1 +1,2 @@\n+a = 1\n+b = 2\n"})
        self.assertEqual((db_res["verdict"]["status"], db_res["verdict"]["exit_code"]), ("PR_TOO_LARGE", 5))

        _, pp = _init_app("pr-policy")
        pp_res = _call(pp, "action.run", {"action": "validate_staging_branch", "event": {"branch": "main", "base_branch": "main"}})
        self.assertEqual((pp_res["verdict"]["status"], pp_res["verdict"]["exit_code"]), ("FIX_CONTRACT", 3))

        _, tw = _init_app("test-writer")
        tw_res = _serve_with_host(tw, "action.run", {"action": "verify", "event": {"pr": {"commits": [{"sha": _SHA, "message": "[test-writer] empty"}], "changed_files": []}}}, lambda _m, _p: [])
        self.assertEqual((tw_res["result"]["verdict"]["status"], tw_res["result"]["verdict"]["exit_code"]), ("FIX_CONTRACT", 3))


class TestEnvAllowlistSecretsAudit(unittest.TestCase):
    def test_apps_read_secrets_only_via_env_allowlist_and_never_read_dotenv_files(self) -> None:
        for name in EXPECTED_APPS:
            mf = _manifest(name)
            allowlist = set(mf.get("env_allowlist") or [])
            prefixes = tuple(mf.get("env_prefixes") or [])
            for py_path in sorted((APPS_DIR / name).glob("*.py")):
                if name == "antigravity" and py_path.name == "guard.py":
                    continue
                src = py_path.read_text(encoding="utf-8")
                tree = ast.parse(src, filename=str(py_path))
                for node in ast.walk(tree):
                    if isinstance(node, ast.Call) and isinstance(node.func, (ast.Name, ast.Attribute)):
                        fname = node.func.id if isinstance(node.func, ast.Name) else node.func.attr
                        if fname in ("open", "read_text", "read_bytes"):
                            call_src = ast.get_source_segment(src, node) or ""
                            self.assertNotIn(".env", call_src, f"{py_path}: reads .env file: {call_src}")
                            self.assertNotIn(".delivery-gate", call_src, f"{py_path}: reads .delivery-gate file: {call_src}")
                    key_node: ast.AST | None = None
                    if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute):
                        attr, val = node.func.attr, node.func.value
                        if attr == "getenv" and isinstance(val, ast.Name) and val.id == "os" and node.args:
                            key_node = node.args[0]
                        elif attr == "get" and isinstance(val, ast.Attribute) and node.args:
                            if (val.attr == "environ" and isinstance(val.value, ast.Name) and val.value.id == "os") or (val.attr == "env" and isinstance(val.value, ast.Name) and val.value.id == "self"):
                                key_node = node.args[0]
                    elif isinstance(node, ast.Subscript) and isinstance(node.value, ast.Attribute):
                        val = node.value
                        if (val.attr == "environ" and isinstance(val.value, ast.Name) and val.value.id == "os") or (val.attr == "env" and isinstance(val.value, ast.Name) and val.value.id == "self"):
                            key_node = node.slice
                    if key_node is not None:
                        self.assertIsInstance(key_node, ast.Constant, f"{py_path}:{node.lineno} dynamic env key")
                        key = str(key_node.value)
                        self.assertTrue(
                            key in OS_BASE_ENV or key in allowlist or any(key.startswith(p) for p in prefixes),
                            f"{py_path}:{node.lineno} undeclared env var {key!r}",
                        )


def _ado_acq_runner(seen: list[list[str]] | None = None, payload: dict[str, Any] | None = None, rc: int = 0) -> Callable[..., subprocess.CompletedProcess[str]]:
    def _run(cmd: list[str], **_kw: Any) -> subprocess.CompletedProcess[str]:
        if seen is not None:
            seen.append(list(cmd))
        body = payload if payload is not None else {"ok": True, "slot_id": "s1", "lease_token": "t" * 64, "holder": "sess-1", "branch": "main", "state": "active"}
        return subprocess.CompletedProcess(cmd, rc, json.dumps(body), "")

    return _run


def _b_ado_slug(tc: unittest.TestCase) -> None:
    _, app = _init_app("agent-devcontainers-orchestrator", {"repo": "acme/demo"})
    tc.assertEqual(_call(app, "workspace.resolve_project_root", {"raw_path": "."})["project_root"], "acme/demo")


def _b_ado_main_ro(tc: unittest.TestCase) -> None:
    cmds: list[list[str]] = []
    _, app = _init_app("agent-devcontainers-orchestrator", {"repo": "acme/demo"}, runner=_ado_acq_runner(cmds, {"content": "hi"}))
    tc.assertEqual(_call(app, "workspace.fs_read", {"project_root": "acme/demo", "workspace_id": "@main", "path": "README.md"})["content"], "hi")
    tc.assertIn("@main", cmds[-1])
    tc.assertIn("read", cmds[-1])


def _b_ado_clone(tc: unittest.TestCase) -> None:
    cmds: list[list[str]] = []
    _, app = _init_app("agent-devcontainers-orchestrator", {"repo": "acme/demo"}, runner=_ado_acq_runner(cmds, {"cloned": True}))
    tc.assertTrue(_call(app, "workspace.project_clone", {"repo": "acme/demo"})["cloned"])
    tc.assertEqual(cmds[-1][-4:], ["project", "clone", "acme/demo", "--json"])


def _b_ado_inline(tc: unittest.TestCase) -> None:
    with tempfile.TemporaryDirectory() as tmp:
        _, app = _init_app("agent-devcontainers-orchestrator", env={"state_dir": tmp}, runner=_ado_acq_runner())
        tc.assertEqual(_call(app, "workspace.acquire", {"holder": "sess-1", "inline_json": '{"image":"python:3.12"}'})["workspace_id"], "s1")


def _b_ado_fs_and_exec(tc: unittest.TestCase) -> None:
    bodies: list[str] = []
    tok = "t" * 64

    def _run(cmd: list[str], **kw: Any) -> subprocess.CompletedProcess[str]:
        if kw.get("input"):
            bodies.append(str(kw["input"]))
        if "acquire" in cmd:
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True, "slot_id": "s1", "lease_token": tok, "holder": "sess-1", "branch": "main", "state": "active"}), "")
        if "edit" in cmd:
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True, "sha256": "1" * 64}), "")
        if "exec" in cmd:
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"exit_code": 0, "stdout": f"ok {tok}", "stderr": ""}), "")
        return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True, "sha256": "1" * 64}), "")

    with tempfile.TemporaryDirectory() as tmp:
        _, app = _init_app("agent-devcontainers-orchestrator", env={"state_dir": tmp}, runner=_run)
        _call(app, "workspace.acquire", {"project_root": "/projects/demo", "holder": "sess-1", "session_id": "sess-1"})
        _call(app, "workspace.fs_edit", {"project_root": "/projects/demo", "workspace_id": "s1", "path": "a.py", "edits": [{"old_string": "x", "new_string": "y", "replace_all": True}], "expected_sha256": "0" * 64})
        tc.assertTrue(json.loads(bodies[-1]).get("replace_all"))
        ex = _call(app, "workspace.exec", {"project_root": "/projects/demo", "workspace_id": "s1", "command": ["echo", "hi"]})
        tc.assertEqual(ex["stdout"], "ok [REDACTED]")


def _b_ado_secrets(tc: unittest.TestCase) -> None:
    _, app = _init_app("agent-devcontainers-orchestrator")
    for p in ("/run/devcontainer-orchestrator/orchestrator.sock", "/state/leases/a.json", "/state/signing/k.pem", "/state/auth/a", ".devcontainer/agent-devcontainer/agent.env"):
        tc.assertEqual(_call(app, "guard.eval", {"tool_name": "read_file", "args": {"Path": p}, "context": {}})["decision"]["action"], "deny", p)


def _b_ado_release(tc: unittest.TestCase) -> None:
    tok = "t" * 64
    head = "a" * 40

    def _run(cmd: list[str], **_kw: Any) -> subprocess.CompletedProcess[str]:
        if "acquire" in cmd:
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True, "slot_id": "s1", "lease_token": tok, "holder": "sess-1", "branch": "feat/x", "state": "active"}), "")
        if "status" in cmd:
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True, "slots": [{"slot_id": "s1", "holder": "sess-1", "branch": "feat/x", "head_sha": head, "state": "active", "repos": [{"name": "demo", "branch": "feat/x", "head_sha": head}]}]}), "")
        if "exec" in cmd:
            out = f"{head}\x1f\x1ffeat\x1e" if "log" in cmd else f"{head}\n"
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"exit_code": 0, "stdout": out, "stderr": ""}), "")
        return subprocess.CompletedProcess(cmd, 0, json.dumps({"ok": True}), "")

    with tempfile.TemporaryDirectory() as tmp:
        _, app = _init_app("agent-devcontainers-orchestrator", {"repo": "acme/demo"}, {"state_dir": tmp}, runner=_run)
        _call(app, "workspace.acquire", {"project_root": "/projects/demo", "holder": "sess-1", "session_id": "sess-1"})
        err = _call_err(app, "workspace.release", {"project_root": "/projects/demo", "workspace_id": "s1", "holder": "sess-1", "discard": False})
        tc.assertIn("RECEIPT", err["message"].upper())


def _b_ado_holder(tc: unittest.TestCase) -> None:
    _, app = _init_app("agent-devcontainers-orchestrator")
    ok_dec = _call(app, "guard.eval", {"tool_name": "run_command", "tokens": ["devcontainer-orchestrator", "acquire", "--holder", "agent"], "context": {"session_id": "s1", "root_session_id": "r1"}})
    tc.assertNotEqual((ok_dec.get("decision") or {}).get("action"), "deny")
    deny_dec = _call(app, "guard.eval", {"tool_name": "run_command", "tokens": ["devcontainer-orchestrator", "acquire", "--holder", "foreign-9"], "context": {"session_id": "s1", "root_session_id": "r1"}})
    tc.assertEqual(deny_dec["decision"]["action"], "deny")


def _b_ado_cfg_src(tc: unittest.TestCase) -> None:
    seen: list[list[str]] = []
    with tempfile.TemporaryDirectory() as tmp:
        _, app = _init_app("agent-devcontainers-orchestrator", env={"state_dir": tmp}, runner=_ado_acq_runner(seen))
        _call(app, "workspace.acquire", {"project_root": "acme/demo", "holder": "sess-1", "config_source": "remote"})
        tc.assertIn("remote", seen[-1])


def _b_ado_dc_files(tc: unittest.TestCase) -> None:
    with tempfile.TemporaryDirectory() as tmp:
        _, app = _init_app("agent-devcontainers-orchestrator", env={"state_dir": tmp})
        for bad in ({".env": "A=1"}, {"a.pem": "x"}, {"a.key": "x"}, {"../x": "1"}):
            tc.assertIn(_call_err(app, "workspace.acquire", {"project_root": "acme/demo", "holder": "sess-1", "devcontainer_files": bad})["code"], ("INVALID_PARAMS", "PERMISSION_DENIED"))


def _b_ado_creds(tc: unittest.TestCase) -> None:
    _, app = _init_app("agent-devcontainers-orchestrator")
    tc.assertEqual(_call(app, "guard.eval", {"tool_name": "write_file", "args": {"TargetFile": ".devcontainer/agent-devcontainer/agent.env"}, "context": {}})["decision"]["action"], "deny")


def _b_ado_err(code: str) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            _, app = _init_app("agent-devcontainers-orchestrator", env={"state_dir": tmp}, runner=_ado_acq_runner(payload={"ok": False, "error": {"code": code, "message": "err"}}, rc=1))
            err = _call_err(app, "workspace.acquire", {"project_root": "acme/demo", "holder": "sess-1"})
            tc.assertIn(code, err["message"])

    return _check


def _b_ar(sha: str, author: str, is_bot: bool, verdict: str, expected: str, registered: bool = True) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        ar_mod = _load_module("auto-review", "auto_review.py")
        reg = {"acme/demo": {"enabled": True, "paused": False}} if registered else {}
        _, app = _init_app("auto-review", {"repo": "acme/demo"}, runner=lambda cmd: ar_mod.ExecResult(0, json.dumps(reg if "list" in cmd else {"tokens": [], "harnesses": {}}), ""))
        res = _call(app, "reviewer.evaluate", {"pr": {"author": "alice", "head_sha": _SHA, "comments": [{"author": author, "is_bot": is_bot, "created_at": "2026-01-01T00:00:00Z", "body": f'<!-- auto-review: {{"sha":"{sha}","verdict":"{verdict}"}} -->'}]}, "context": {"repo": "acme/demo", "head_sha": _SHA}})
        tc.assertEqual(res["status"], expected)

    return _check


def _b_cr(conc: str, st: str, expected: str) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("check-run", {"options": {"require_ci": True}})
        tc.assertEqual(_call(app, "reviewer.evaluate", {"pr": {"checks": [{"name": "ci", "status": st, "conclusion": conc}]}, "context": {}})["status"], expected)

    return _check


def _b_db(path: str, lines: int, nbytes: int) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("diff-budget")
        tc.assertEqual(_call(app, "reviewer.evaluate", {"pr": {"changed_files": [{"path": path, "additions": lines, "added_bytes": nbytes}]}, "context": {}})["status"], "REFUSED_SIZE")

    return _check


def _b_db_cap(tc: unittest.TestCase) -> None:
    tc.assertIn("diff_check", _manifest("diff-budget")["capabilities"])
    _, app = _init_app("diff-budget")
    tc.assertEqual(_call(app, "action.run", {"action": "check", "diff_text": "--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+x = 1\n"})["status"], "OK")


def _b_ex(body: str, expected: str) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("executors")
        tc.assertEqual(_call(app, "reviewer.evaluate", {"pr": {"body": body}, "context": {}})["status"], expected)

    return _check


def _b_gh_guard(toks: list[str]) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("github")
        tc.assertEqual(_call(app, "guard.eval", {"tool_name": "run_command", "tokens": toks})["decision"]["action"], "deny", toks)

    return _check


def _b_gh_workflows(tc: unittest.TestCase) -> None:
    mod = _load_module("github", "github_app.py")
    app = mod.GitHubApp()
    init = _call(app, "initialize", {"app": "github", "config": {"options": {"protect_workflows": True}}})
    tc.assertIn(".github/workflows/**", init["protected_path_globs"])


def _b_gh_auth(tc: unittest.TestCase) -> None:
    mod = _load_module("github", "github_app.py")
    _, app = _init_app("github", runner=lambda _c, **_kw: mod.ExecResult(1, "", "gh auth login required"))
    tc.assertEqual(_call_err(app, "forge.fetch_pr_snapshot", {"repo": "acme/demo", "pr_number": 1})["code"], "BLOCKED_INFRA")


def _b_ghi_open(tc: unittest.TestCase) -> None:
    mod = _load_module("github-issues", "github_issues_app.py")
    _, app = _init_app("github-issues", {"options": {"repos": ["acme/demo"]}}, runner=lambda _c, **_kw: mod.ExecResult(0, json.dumps({"state": "open"}), ""))
    tc.assertEqual(_call(app, "tracker.extract_refs", {"text": "Fixes #12"})["refs"][0]["key"], "acme/demo#12")
    tc.assertEqual(_call(app, "tracker.validate_open", {"key": "acme/demo#12"})["status"], "VALID")


def _b_ghi_markers(tc: unittest.TestCase) -> None:
    mod = _load_module("github-issues", "github_issues_app.py")
    existing = {"number": 5, "body": "<!-- plan:feat/x -->\nfeat/x\n- [x] T1: done (Part of acme/demo#5)\n"}
    patched: list[dict[str, Any]] = []
    _, app = _init_app("github-issues", {"options": {"repos": ["acme/demo"]}}, runner=lambda cmd, input_text=None: (patched.append(json.loads(input_text or "{}")) if "PATCH" in cmd else None, mod.ExecResult(0, json.dumps(existing if "PATCH" in cmd else [existing]), ""))[1])
    out = _call(app, "tracker.ensure_plan_tickets", {"staging_branch": "feat/x", "plan": [{"task_id": "T1", "title": "done"}, {"task_id": "T2", "title": "todo"}]})
    tc.assertEqual(out["parent_id"], "acme/demo#5")
    tc.assertIn("<!-- plan:feat/x -->", patched[-1]["body"])


def _b_ghi_guard(tc: unittest.TestCase) -> None:
    tc.assertEqual(_manifest("github-issues")["provides"], ["tracker", "guard"])
    mod = _load_module("github-issues", "github_issues_app.py")

    def _run(cmd: list[str], **_kw: Any) -> Any:
        if cmd[-1].endswith("/10"):
            return mod.ExecResult(0, json.dumps({"number": 10, "title": "Epic", "body": "Goal", "state": "open"}), "")
        return mod.ExecResult(0, json.dumps({"number": 42, "title": "Sub", "body": "Part of #10", "state": "open"}), "")

    with tempfile.TemporaryDirectory() as sd:
        _, app = _init_app("github-issues", {"options": {"repos": ["acme/demo"]}}, env={"state_dir": sd}, runner=_run)
        tc.assertEqual(_call(app, "guard.eval", {"tool_name": "run_command", "tokens": ["gh", "issue", "create", "--title", "x"], "context": {}})["decision"]["action"], "allow")
        tc.assertEqual(_call(app, "guard.eval", {"tool_name": "slot_edit", "args": {"path": "a.py"}, "context": {"workspace_id": "w1", "branch": "feat/no-ref"}})["decision"]["action"], "deny")
        tc.assertEqual(_call(app, "guard.eval", {"tool_name": "slot_edit", "args": {"path": "a.py"}, "context": {"workspace_id": "w1", "branch": "feat/42-guard"}})["decision"]["action"], "allow")
        tkt = _call(app, "tracker.get_tickets", {"refs": [{"tracker_kind": "github-issues", "key": "acme/demo#42", "raw": "#42"}]})
        tc.assertEqual(tkt["status"], "VALID")
        tc.assertEqual(tkt["tickets"][0]["parent"]["key"], "acme/demo#10")


def _b_ha(reviews: list[dict[str, Any]], expected: str) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("human-approval", {"options": {"exclude_body_markers": ["<!-- bot:"]}})
        tc.assertEqual(_call(app, "reviewer.evaluate", {"pr": {"author": "alice", "head_sha": _SHA, "reviews": reviews}, "context": {"head_sha": _SHA}})["status"], expected)

    return _check


def _b_lin_open(tc: unittest.TestCase) -> None:
    _, app = _init_app("linear", {"options": {"teams": ["ENG"]}}, transport=lambda _q, _v: {"data": {"issue": {"id": "1", "identifier": "ENG-42", "state": {"name": "In Progress", "type": "started"}}}})
    tc.assertEqual(_call(app, "tracker.extract_refs", {"text": "ENG-42"})["refs"][0]["key"], "ENG-42")
    tc.assertEqual(_call(app, "tracker.validate_open", {"key": "ENG-42"})["status"], "VALID")


def _b_lin_teams(tc: unittest.TestCase) -> None:
    _, app = _init_app("linear", {"options": {"teams": ["ENG"]}}, transport=lambda _q, _v: {"data": {}})
    tc.assertEqual(_call(app, "tracker.validate_open", {"key": "OPS-2"})["status"], "INVALID")


def _b_lin_markers(tc: unittest.TestCase) -> None:
    updates: list[dict[str, Any]] = []

    def tr(q: str, v: dict[str, Any]) -> dict[str, Any]:
        if "issues(" in q:
            return {"data": {"issues": {"nodes": [{"id": "u1", "identifier": "ENG-1", "title": "[feat/x] Plan", "description": "<!-- plan:feat/x -->\nfeat/x", "state": {"type": "started"}, "team": {"id": "t1"}, "children": {"nodes": [], "pageInfo": {"hasNextPage": False}}}]}}}
        updates.append(v)
        return {"data": {"issueUpdate": {"success": True}}}

    _, app = _init_app("linear", {"options": {"teams": ["ENG"]}}, transport=tr)
    _call(app, "tracker.ensure_plan_tickets", {"staging_branch": "feat/x", "plan": [{"task_id": "T1", "title": "one"}]})
    tc.assertIn("<!-- plan:feat/x -->", updates[-1]["d"])


def _b_lin_key(tc: unittest.TestCase) -> None:
    _, app = _init_app("linear")
    with mock.patch.dict(os.environ, {"LINEAR_API_KEY": ""}, clear=False):
        tc.assertEqual(_call(app, "tracker.validate_open", {"key": "ENG-1"})["status"], "BLOCKED_INFRA")


def _b_lin_guard(tc: unittest.TestCase) -> None:
    tc.assertEqual(_manifest("linear")["provides"], ["tracker", "guard"])
    tr = lambda _q, _v: {"data": {"issue": {"id": "u42", "identifier": "ENG-42", "title": "Sub", "description": "Body", "state": {"name": "Started", "type": "started"}, "parent": {"identifier": "ENG-10", "title": "Epic", "description": "Goal", "state": {"name": "Todo", "type": "unstarted"}}}}}
    with tempfile.TemporaryDirectory() as sd:
        _, app = _init_app("linear", {"options": {"teams": ["ENG"]}}, env={"state_dir": sd}, transport=tr)
        tc.assertEqual(_call(app, "guard.eval", {"tool_name": "save_issue", "args": {"title": "x"}, "context": {}})["decision"]["action"], "allow")
        tc.assertEqual(_call(app, "guard.eval", {"tool_name": "slot_edit", "args": {"path": "a.py"}, "context": {"workspace_id": "w1", "branch": "feat/no-ref"}})["decision"]["action"], "deny")
        tc.assertEqual(_call(app, "guard.eval", {"tool_name": "slot_edit", "args": {"path": "a.py"}, "context": {"workspace_id": "w1", "branch": "feat/eng-42-guard"}})["decision"]["action"], "allow")
        tkt = _call(app, "tracker.get_tickets", {"refs": [{"tracker_kind": "linear", "key": "ENG-42", "raw": "ENG-42"}]})
        tc.assertEqual(tkt["status"], "VALID")
        tc.assertEqual(tkt["tickets"][0]["parent"]["key"], "ENG-10")


def _b_lw_repo(fn: Callable[[unittest.TestCase, Any, Path, Path], None]) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo, sd = Path(tmp) / "repo", Path(tmp) / "state"
            repo.mkdir()
            _init_git_repo(repo)
            _, app = _init_app("local-worktree", {"project_root": str(repo)}, {"state_dir": str(sd)})
            fn(tc, app, repo, sd)

    return _check


def _b_paa(fail: bool) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("pr-auto-assign")
        seen: list[dict[str, Any]] = []
        cb = (lambda _m, _p: (_ for _ in ()).throw(RuntimeError("down"))) if fail else (lambda m, p: (seen.append({"m": m, **p}), {"ok": True})[1])
        resp = _serve_with_host(app, "action.run", {"action": "assign", "event": {"repo": "acme/demo", "pr_number": 9, "options": {"assignees": ["octocat"]}}}, cb)
        if fail:
            tc.assertEqual(resp["result"]["verdict"]["status"], "BLOCKED_INFRA")
        else:
            tc.assertEqual(seen[-1]["assignees"], ["octocat"])

    return _check


def _b_pp(opts: dict[str, Any], pr: dict[str, Any], ctx: dict[str, Any], expected: str) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("pr-policy", {"options": opts})
        tc.assertEqual(_call(app, "reviewer.evaluate", {"pr": pr, "context": ctx})["status"], expected)

    return _check


def _b_sr(diff_text: str | None = None, pr: dict[str, Any] | None = None, opts: dict[str, Any] | None = None) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("self-review", {"options": opts or {}})
        payload: dict[str, Any] = {"action": "run"}
        if diff_text is not None:
            payload["diff_text"] = diff_text
        if pr is not None:
            payload["event"] = {"pr": pr}
        tc.assertEqual(_call(app, "action.run", payload)["verdict"]["status"], "FIX_FINDINGS")

    return _check


def _b_starter_doc(check_fn: Callable[[unittest.TestCase, str], None]) -> Callable[[unittest.TestCase], None]:
    return lambda tc: check_fn(tc, (APPS_DIR / "starter" / "AGENTS.md").read_text(encoding="utf-8"))


def _b_starter_run(require_clean: bool) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("starter")
        res = _call(app, "action.run", {"action": "check", "options": {"forbidden_substrings": ["BAD_TOK"], "require_clean": require_clean}, "diff_text": "--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+BAD_TOK\n"})
        if require_clean:
            tc.assertEqual(res["verdict"]["status"], "FIX_FINDINGS")
        else:
            tc.assertTrue(res["findings"])

    return _check


def _b_ts_eval(body: str, expected: str, *, ctx: dict[str, Any] | None = None, opts: dict[str, Any] | None = None) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        _, app = _init_app("task-spec", {"options": opts or {}})
        tc.assertEqual(_call(app, "reviewer.evaluate", {"pr": {"body": body}, "context": ctx or {}})["status"], expected)

    return _check


def _b_ts_epic(tc: unittest.TestCase) -> None:
    _, app = _init_app("task-spec")
    tkt = {"key": "T-1", "body": "## Problem\nSub\n\n## Boundaries\nScope\n", "state": "open", "parent": {"key": "E-1", "body": "## Acceptance Criteria\n- [ ] Parent AC\n", "state": "open"}}
    ctx = {"active_roles": {"tracker": {"enabled": True}}, "tickets": [tkt]}
    tc.assertEqual(_call(app, "reviewer.evaluate", {"pr": {"body": ""}, "context": ctx})["status"], "FINDINGS")
    tc.assertEqual(_call(app, "guard.eval", {"tool_name": "slot_edit", "args": {"path": "a.py"}, "context": ctx})["decision"]["action"], "deny")


def _b_ts_boardless_guard(tc: unittest.TestCase) -> None:
    _, app = _init_app("task-spec")
    tc.assertEqual(_call(app, "guard.eval", {"tool_name": "invoke_subagent", "args": {"Prompt": "short"}, "context": {}})["decision"]["action"], "deny")
    tc.assertEqual(_call(app, "guard.eval", {"tool_name": "swarm", "args": {"action": "add", "brief": "short"}, "context": {}})["decision"]["action"], "deny")
    ok_spec = "## Problem\nFix.\n\n## Boundaries\nOnly a.py.\n\n## Acceptance Criteria\n- [ ] ok\n"
    tc.assertEqual(_call(app, "guard.eval", {"tool_name": "invoke_subagent", "args": {"Prompt": ok_spec}, "context": {}})["decision"]["action"], "allow")


def _b_tw(commits: list[tuple[str, str]], b2t: list[tuple[str, str]], t2h: list[tuple[str, str]] = ()) -> Callable[[unittest.TestCase], None]:  # type: ignore[assignment]
    def _check(tc: unittest.TestCase) -> None:
        mod = _load_module("test-writer", "test_writer.py")
        res = mod.validate_test_writer(
            [mod.CommitInfo(sha, msg) for sha, msg in commits],
            [mod.ChangedFile(p, additions=1, patch=pt) for p, pt in b2t],
            [mod.ChangedFile(p, status="removed") for p, _ in t2h],
        )
        tc.assertFalse(res.valid)

    return _check


def _b_tw_guard(tc: unittest.TestCase) -> None:
    with tempfile.TemporaryDirectory() as tmp_sd:
        tc.assertIn("guard", _manifest("test-writer")["provides"])
        _, tw = _init_app("test-writer", env={"state_dir": tmp_sd})
        tc.assertEqual(
            _call(tw, "guard.eval", {"tool_name": "slot_edit", "args": {"path": ".github/workflows/ci.yml"}, "context": {}})["decision"]["action"],
            "allow",
        )
        tc.assertEqual(
            _serve_with_host(
                tw,
                "guard.eval",
                {"tool_name": "slot_edit", "args": {"path": "src/prod.py"}, "context": {"workspace_id": "w1", "branch": "feat/1"}},
                lambda _m, _p: {"commits": []},
            )["result"]["decision"]["action"],
            "deny",
        )


def _b_ag_guard(tc: unittest.TestCase) -> None:
    guard = _load_module("antigravity", "guard.py")
    with tempfile.TemporaryDirectory() as tmp:
        repo = Path(tmp) / "repo"
        (repo / ".delivery-gate").mkdir(parents=True)
        (repo / ".delivery-gate" / "config.json").write_text('{"version": 3}', encoding="utf-8")
        for ws in ("branch", "share"):
            tc.assertEqual(guard.evaluate_hook({"conversationId": "c1", "cwd": str(repo), "toolCall": {"name": "invoke_subagent", "args": {"TypeName": "self", "Role": "W", "Prompt": "p", "Workspace": ws}}})["decision"], "deny")
    for sec in (".env", "~/.ssh/id_ed25519", "cert.pem", "priv.key"):
        tc.assertEqual(guard.evaluate_hook({"conversationId": "c1", "toolCall": {"name": "read_file", "args": {"TargetFile": sec}}})["decision"], "deny")


def _b_harness_manifest(name: str) -> Callable[[unittest.TestCase], None]:
    def _check(tc: unittest.TestCase) -> None:
        g = _manifest(name).get("guard") or {}
        req = ["protected_paths", "mutating_tools", "payload_mapping", "response_mapping"]
        if name == "antigravity":
            tc.assertEqual(g.get("coordinator_blocked_tools"), [], f"{name} must have empty guard.coordinator_blocked_tools")
        else:
            req.extend(["coordinator_blocked_tools", "exec_tools"])
        for k in req:
            if name == "antigravity" and k == "coordinator_blocked_tools":
                tc.assertIn(k, g, f"{name} missing guard.{k}")
                tc.assertIsInstance(g.get(k), list, f"{name} invalid guard.{k}")
            else:
                tc.assertTrue(g.get(k), f"{name} missing guard.{k}")

    return _check


AGENTS_BARRIERS: dict[str, dict[str, Callable[[unittest.TestCase], None]]] = {
    "agent-devcontainers-orchestrator": {
        "prefer_owner_repo_slug": _b_ado_slug,
        "main_ro_inspection": _b_ado_main_ro,
        "project_clone": _b_ado_clone,
        "acquire_inline_without_project": _b_ado_inline,
        "fs_edit_and_exec_no_token_leak": _b_ado_fs_and_exec,
        "guard_blocks_secret_paths": _b_ado_secrets,
        "release_requires_receipt_or_discard": _b_ado_release,
        "holder_rewrite_and_foreign_fail": _b_ado_holder,
        "config_source_modes": _b_ado_cfg_src,
        "devcontainer_files_limits_and_secrets": _b_ado_dc_files,
        "credentials_never_in_devcontainer_files": _b_ado_creds,
        "err_devcontainer_missing": _b_ado_err("ERR_DEVCONTAINER_MISSING"),
        "err_ram_locked": _b_ado_err("ERR_RAM_LOCKED"),
    },
    "auto-review": {
        "trusted_marker_head_sha": _b_ar("b" * 40, "bot[bot]", True, "clean", "WAIT"),
        "findings_block_merge": _b_ar(_SHA, "bot[bot]", True, "findings", "FINDINGS"),
        "forged_marker_ignored": _b_ar(_SHA, "alice", False, "clean", "WAIT"),
        "blocked_infra_unregistered": _b_ar(_SHA, "bot[bot]", True, "clean", "BLOCKED_INFRA", registered=False),
    },
    "check-run": {
        "failing_check_findings": _b_cr("failure", "completed", "FINDINGS"),
        "pending_check_wait": _b_cr("", "in_progress", "WAIT"),
        "path_rules_migration": lambda tc: tc.assertIn("docs_only", _manifest("check-run")["migration"]["flag_disables"]),
    },
    "diff-budget": {
        "prod_limits": _b_db("src/x.py", 601, 100),
        "test_limits": _b_db("tests/test_x.py", 1501, 100),
        "zero_limits": _b_db("README.md", 1, 2097153),
        "diff_check_capability": _b_db_cap,
        "no_override_weakening": lambda tc: tc.assertEqual(_manifest("diff-budget")["option_weakening"]["max_prod_lines"], "increase"),
    },
    "downstream-remind": {
        "options_schema_defines_globs_and_message": lambda tc: tc.assertTrue(
            {"when_any_files_match", "message"}.issubset(
                _manifest("downstream-remind")["agent"]["options_schema"]["properties"]
            )
        ),
        "advisory_reminder_on_match": lambda tc: tc.assertEqual(
            _rpc_stdio(
                REPO_ROOT,
                APPS_DIR / "downstream-remind" / "main.go",
                [
                    {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "downstream-remind"}},
                    {"api_version": 1, "id": 2, "method": "action.run", "params": {"action": "remind", "event": {"changed_files": ["api/v1.json"], "options": {"when_any_files_match": ["api/**"], "message": "check dependents"}}}},
                    {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
                ],
            )[1]["result"]["reason"],
            "reminder",
        ),
        "never_blocks_on_no_match": lambda tc: tc.assertEqual(
            _rpc_stdio(
                REPO_ROOT,
                APPS_DIR / "downstream-remind" / "main.go",
                [
                    {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "downstream-remind"}},
                    {"api_version": 1, "id": 2, "method": "action.run", "params": {"action": "remind", "event": {"changed_files": ["docs/notes.md"], "options": {"when_any_files_match": ["api/**"], "message": "check dependents"}}}},
                    {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
                ],
            )[1]["result"]["decision"],
            "continue",
        ),
    },
    "executors": {
        "markers_required": _b_ex("plain", "FINDINGS"),
        "non_comment_entry_required": _b_ex("<!-- EXECUTORS:START -->\n# comment\n<!-- EXECUTORS:END -->", "FINDINGS"),
        "path_rules_migration": lambda tc: tc.assertIn("executors", _manifest("executors")["migration"]["gate_keys"]),
    },
    "github": {
        "deny_gh_pr_merge": _b_gh_guard(["gh", "-R", "acme/demo", "pr", "merge", "--admin", "1"]),
        "deny_repo_delete_no_review": _b_gh_guard(["gh", "repo", "delete", "acme/demo"]),
        "workflow_protection_needs_owner": _b_gh_workflows,
        "config_example_v3": lambda tc: tc.assertEqual(_manifest("github")["agent"]["config_example"]["version"], 3),
        "auth_failure_blocked_infra": _b_gh_auth,
    },
    "github-issues": {
        "open_ref_extract_and_validate": _b_ghi_open,
        "plan_and_task_markers": _b_ghi_markers,
        "repos_scope_enforced": lambda tc: tc.assertEqual(_call(_init_app("github-issues", {"options": {"repos": ["acme/demo"]}})[1], "tracker.validate_open", {"key": "other/repo#1"})["status"], "INVALID"),
        "auth_failure_blocked_infra": lambda tc: tc.assertEqual(_call(_init_app("github-issues", runner=lambda _c, **_kw: _load_module("github-issues", "github_issues_app.py").ExecResult(1, "", "not logged into"))[1], "tracker.health", {})["status"], "BLOCKED_INFRA"),
        "guard_and_get_tickets": _b_ghi_guard,
    },
    "human-approval": {
        "min_approvals_head_sha": _b_ha([], "NEEDS_OWNER"),
        "changes_requested_findings": _b_ha([{"author": "bob", "state": "CHANGES_REQUESTED", "commit_oid": _SHA}], "FINDINGS"),
        "stale_approval_rejected": _b_ha([{"author": "bob", "state": "APPROVED", "commit_oid": "b" * 40}], "NEEDS_OWNER"),
        "bots_and_excluded_markers_ignored": _b_ha([{"author": "bot[bot]", "is_bot": True, "state": "APPROVED", "commit_oid": _SHA}, {"author": "bob", "body": "<!-- bot: -->", "state": "APPROVED", "commit_oid": _SHA}], "NEEDS_OWNER"),
    },
    "linear": {
        "open_key_extract_and_validate": _b_lin_open,
        "teams_allowlist_enforced": _b_lin_teams,
        "plan_and_task_markers": _b_lin_markers,
        "missing_api_key_blocked_infra": _b_lin_key,
        "guard_and_get_tickets": _b_lin_guard,
    },
    "local-worktree": {
        "acquire_and_resume_lease": _b_lw_repo(lambda tc, app, repo, _sd: (acq := _call(app, "workspace.acquire", {"project_root": str(repo), "holder": "s1", "session_id": "s1"}), tc.assertEqual(_call(app, "workspace.resume", {"project_root": str(repo), "workspace_id": acq["workspace_id"], "holder": "s1"})["workspace_id"], acq["workspace_id"]), _call(app, "workspace.release", {"project_root": str(repo), "workspace_id": acq["workspace_id"], "holder": "s1", "discard": True}))[0]),
        "main_ro_inspection": _b_lw_repo(lambda tc, app, repo, _sd: tc.assertEqual(_call(app, "workspace.fs_read", {"project_root": str(repo), "workspace_id": "@main", "path": "a.txt"})["content"], "hi\n")),
        "writable_roots_worktree": _b_lw_repo(lambda tc, app, repo, _sd: tc.assertTrue(any("worktrees" in r for r in _call(app, "workspace.writable_roots", {"project_root": str(repo)})["writable_roots"]))),
        "protect_host_dg_and_leases": _b_lw_repo(lambda tc, app, repo, sd: [tc.assertEqual(_call(app, "guard.eval", {"tool_name": "write_file", "args": {"TargetFile": t}, "context": {"project_root": str(repo), "state_dir": str(sd), "is_coordinator": False}})["decision"]["action"], "deny", t) for t in (str(repo / "a.txt"), str(repo / ".delivery-gate" / "config.json"), str(sd / "local-leases" / "x.json"))]),
        "coordinator_ro_barrier": _b_lw_repo(lambda tc, app, repo, sd: tc.assertEqual(_call(app, "guard.eval", {"tool_name": "write_file", "args": {"TargetFile": str(sd / "worktrees" / "w1" / "a.txt")}, "context": {"project_root": str(repo), "state_dir": str(sd), "is_coordinator": True}})["decision"]["action"], "deny")),
        "release_discard_ask": lambda tc: tc.assertEqual(_call(_init_app("local-worktree")[1], "guard.eval", {"tool_name": "run_command", "tokens": ["delivery-gate", "workspace", "release", "--discard"], "context": {}})["decision"]["action"], "ask"),
    },
    "pr-auto-assign": {
        "assigns_via_host_forge_assign": _b_paa(fail=False),
        "host_failure_blocked_infra": _b_paa(fail=True),
    },
    "pr-policy": {
        "manual_directive_and_labels": _b_pp({}, {"body": "<!-- gate: merge = manual -->", "base_ref": "main", "labels": [], "changed_files": []}, {"finding_commits": []}, "READY_NO_MERGE"),
        "protected_path_globs_needs_owner": _b_pp({"protected_path_globs": ["secrets/**"]}, {"body": "", "base_ref": "main", "labels": [], "changed_files": [{"path": "secrets/k.txt"}]}, {"finding_commits": []}, "NEEDS_OWNER"),
        "validate_staging_branch": lambda tc: tc.assertEqual(_call(_init_app("pr-policy", {"options": {"protected_branch_globs": ["release/*"]}})[1], "action.run", {"action": "validate_staging_branch", "event": {"branch": "release/1", "base_branch": "main"}})["verdict"]["status"], "FIX_CONTRACT"),
        "circuit_breaker_trips": _b_pp({"max_review_rejections": 1}, {"body": "", "base_ref": "main", "labels": [], "changed_files": []}, {"finding_commits": ["c1", "c2"]}, "CIRCUIT_BREAKER"),
    },
    "self-review": {
        "debug_leftovers_flagged": _b_sr(diff_text="--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+pdb.set_trace()\n"),
        "empty_assertions_flagged": _b_sr(diff_text="--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+assert True\n"),
        "max_files_enforced": _b_sr(pr={"changed_files": [{"path": "a.py", "patch": ""}, {"path": "b.py", "patch": ""}]}, opts={"max_files": 1}),
    },
    "starter": {
        "agents_md_lf_concise": lambda tc: tc.assertNotIn(b"\r\n", (APPS_DIR / "starter" / "AGENTS.md").read_bytes()),
        "single_idea_sentences": _b_starter_doc(lambda tc, txt: [tc.assertLessEqual(len(ln.split()), 25) for ln in txt.splitlines() if ln.strip().startswith("- ")]),
        "own_domain_only": _b_starter_doc(lambda tc, txt: [tc.assertNotIn(o, txt) for o in EXPECTED_APPS if o != "starter"]),
        "no_core_duplication": _b_starter_doc(lambda tc, txt: [tc.assertNotIn(tok, txt) for tok in ("core/", "runtime/", "adapters/")]),
        "action_check_flags_substrings": _b_starter_run(require_clean=False),
        "require_clean_tightens": _b_starter_run(require_clean=True),
    },
    "task-spec": {
        "required_sections_enforced": _b_ts_eval("## Problem\nFix.\n", "FINDINGS"),
        "acceptance_criteria_requires_list_item": _b_ts_eval("## Problem\nFix.\n\n## Boundaries\nScope.\n\n## Acceptance Criteria\nProse only.\n", "FINDINGS"),
        "epic_never_inherits_acceptance_criteria": _b_ts_epic,
        "boardless_subagent_and_swarm_guard": _b_ts_boardless_guard,
        "boardless_pr_spec_required": _b_ts_eval("## Problem\nFix.\n\n## Boundaries\nScope.\n\n## Acceptance Criteria\n- [ ] ok\n", "CLEAN"),
    },
    "test-writer": {
        "requires_test_writer_commit": _b_tw([(_SHA, "feat: x")], [("tests/test_a.py", "@@ -0,0 +1 @@\n+assert True\n")]),
        "only_test_fixture_doc": _b_tw([(_SHA, "[test-writer] t")], [("src/prod.py", "@@ -0,0 +1 @@\n+x = 1\n")]),
        "executable_test_and_assertion_no_skip": _b_tw([(_SHA, "[test-writer] t")], [("tests/test_a.py", "@@ -0,0 +1 @@\n+x = 1\n")]),
        "post_commit_tamper_rejected": _b_tw([(_SHA, "[test-writer] t"), ("b" * 40, "feat: w")], [("tests/test_a.py", "@@ -0,0 +1 @@\n+assert x == 1\n")], [("tests/test_a.py", "")]),
        "skip_and_path_rules_migration": lambda tc: tc.assertIn("docs_only", _manifest("test-writer")["migration"]["flag_disables"]),
        "guard_provides_and_pre_edit": _b_tw_guard,
    },
    "antigravity": {
        "invoke_subagent_and_secrets_guard": _b_ag_guard,
        "guard_manifest_complete": _b_harness_manifest("antigravity"),
    },
    "claude-code": {"guard_manifest_complete": _b_harness_manifest("claude-code")},
    "cursor": {"guard_manifest_complete": _b_harness_manifest("cursor")},
}


class TestAgentsMdCodeBarriers(unittest.TestCase):
    def test_every_agents_md_rule_has_an_executable_barrier_and_passes(self) -> None:
        self.assertEqual(set(AGENTS_BARRIERS), set(EXPECTED_APPS))
        bullet_re = re.compile(r"^(?:-|\d+\.)\s+")
        for name in EXPECTED_APPS:
            agents_path = APPS_DIR / name / "AGENTS.md"
            if agents_path.is_file():
                bullets = [ln.strip() for ln in agents_path.read_text(encoding="utf-8").splitlines() if bullet_re.match(ln.strip())]
                self.assertGreaterEqual(len(AGENTS_BARRIERS[name]), len(bullets), f"{name}: AGENTS_BARRIERS must cover all {len(bullets)} AGENTS.md rules")
            for rule_name, fn in AGENTS_BARRIERS[name].items():
                with self.subTest(app=name, rule=rule_name):
                    fn(self)


class TestMinimalDefaultPreset(unittest.TestCase):
    def test_index_minimal_public_default_preset(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertEqual(index["default_presets"], ["github-default"])
        self.assertEqual(index["presets"]["github-default"]["requires_apps"], ["github", "check-run", "pr-policy"])
        self.assertEqual(index["default_apps"], ["github", "check-run", "pr-policy"])
        self.assertEqual(index["default_harness"], "antigravity")


if __name__ == "__main__":
    unittest.main()
