"""Catalog, manifest, preset, portability, release-script, and subprocess stdio contract tests."""

from __future__ import annotations

import hashlib
import json
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any, Mapping, Sequence

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT / "scripts") not in sys.path:
    sys.path.insert(0, str(REPO_ROOT / "scripts"))

import build_index  # noqa: E402
import sync_release_checksums  # noqa: E402

VALID_OPTION_WEAKENING_MODES = frozenset(
    {
        "increase",
        "decrease",
        "true",
        "false",
        "subset_of_base",
        "superset_of_base",
        "rule_map",
        "any_change",
        "never",
    }
)
VALID_PROVIDES = frozenset(
    {"workspace", "forge", "tracker", "reviewer", "hooks", "guard", "harness", "presets", "skill"}
)
IDENT_RE = re.compile(r"^[A-Za-z0-9._-]+$")
URL_SCHEME_RE = re.compile(r"(?:https?|ssh|git|file)://", re.I)
HOME_PATH_RE = re.compile(r"(?:/home/|/Users/|[A-Za-z]:[\\/])", re.I)
PLATFORMS = ("windows-amd64", "linux-amd64", "darwin-arm64")

APP_ENTRYPOINTS: dict[str, Path] = {
    "starter": REPO_ROOT / "apps" / "starter" / "main.go",
    "local-worktree": REPO_ROOT / "apps" / "local-worktree" / "main.go",
    "github": REPO_ROOT / "apps" / "github" / "main.go",
    "github-issues": REPO_ROOT / "apps" / "github-issues" / "main.go",
    "linear": REPO_ROOT / "apps" / "linear" / "main.go",
    "agent-devcontainers-orchestrator": REPO_ROOT / "apps" / "agent-devcontainers-orchestrator" / "main.go",
    "auto-review": REPO_ROOT / "apps" / "auto-review" / "main.go",
    "check-run": REPO_ROOT / "apps" / "check-run" / "main.go",
    "diff-budget": REPO_ROOT / "apps" / "diff-budget" / "main.go",
    "downstream-remind": REPO_ROOT / "apps" / "downstream-remind" / "main.go",
    "pr-policy": REPO_ROOT / "apps" / "pr-policy" / "main.go",
    "human-approval": REPO_ROOT / "apps" / "human-approval" / "main.go",
    "task-spec": REPO_ROOT / "apps" / "task-spec" / "main.go",
    "test-writer": REPO_ROOT / "apps" / "test-writer" / "main.go",
    "pr-auto-assign": REPO_ROOT / "apps" / "pr-auto-assign" / "main.go",
    "antigravity": REPO_ROOT / "apps" / "antigravity" / "main.go",
    "claude-code": REPO_ROOT / "apps" / "claude-code" / "main.go",
    "cursor": REPO_ROOT / "apps" / "cursor" / "main.go",
    "local-checkout-sync": REPO_ROOT / "apps" / "local-checkout-sync" / "main.go",
    "release-receipt-gate": REPO_ROOT / "apps" / "release-receipt-gate" / "main.go",
    "breaker-auto-park": REPO_ROOT / "apps" / "breaker-auto-park" / "main.go",
    "staging-workflow": REPO_ROOT / "apps" / "staging-workflow" / "main.go",
    "host-node-guard": REPO_ROOT / "apps" / "host-node-guard" / "main.go",
    "untrusted-repo-guard": REPO_ROOT / "apps" / "untrusted-repo-guard" / "main.go",
    "osv-pkg-guard": REPO_ROOT / "apps" / "osv-pkg-guard" / "main.go",
    "socket-pkg-guard": REPO_ROOT / "apps" / "socket-pkg-guard" / "main.go",
    "ai-config-guard": REPO_ROOT / "apps" / "ai-config-guard" / "main.go",
    "host-shell-exec-guard": REPO_ROOT / "apps" / "host-shell-exec-guard" / "main.go",
    "lockfile-integrity-guard": REPO_ROOT / "apps" / "lockfile-integrity-guard" / "main.go",
    "archive-ingress-guard": REPO_ROOT / "apps" / "archive-ingress-guard" / "main.go",
    "destructive-cmd-guard": REPO_ROOT / "apps" / "destructive-cmd-guard" / "main.go",
    "git-push-guard": REPO_ROOT / "apps" / "git-push-guard" / "main.go",
    "host-tools-guard": REPO_ROOT / "apps" / "host-tools-guard" / "main.go",
    "shell-harness": REPO_ROOT / "apps" / "shell-harness" / "main.go",
}
DECLARATIVE_ASK_RULE_GUARD_APPS = frozenset({"ssh-guard", "secrets-guard"})
DECLARATIVE_BARRIER_GUARD_APPS = frozenset(
    {"host-barrier", "coordinator-barrier", "engine-self-protection"}
)
DECLARATIVE_GUARD_APPS = DECLARATIVE_ASK_RULE_GUARD_APPS | DECLARATIVE_BARRIER_GUARD_APPS
PURE_SKILL_APPS = frozenset(
    {
        "fast-tests",
        "pr-slicing",
        "skill-authoring",
        "test-audit",
        "ui-architecture",
        "ui-delivery",
    }
)
EXCLUDED_HANDBOOK_SKILLS = frozenset({"spawn-architect", "stress-test-idea", "vps-ci-runners"})
AGENT_FACING_APPS = (frozenset(APP_ENTRYPOINTS) | DECLARATIVE_GUARD_APPS) - {
    "antigravity",
    "claude-code",
    "cursor",
}


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _walk_strings(node: Any):
    if isinstance(node, str):
        yield node
    elif isinstance(node, Mapping):
        for v in node.values():
            yield from _walk_strings(v)
    elif isinstance(node, Sequence) and not isinstance(node, (str, bytes)):
        for item in node:
            yield from _walk_strings(item)


def _rpc_subprocess(entry: Path, requests: list[dict[str, Any]]) -> list[dict[str, Any]]:
    payload = "\n".join(json.dumps(r) for r in requests) + "\n"
    cmd = (
        ["go", "run", f"./apps/{entry.parent.name}", "--stdio"]
        if entry.suffix == ".go"
        else [sys.executable, "-B", str(entry), "--stdio"]
    )
    proc = subprocess.run(
        cmd,
        cwd=str(REPO_ROOT),
        input=payload,
        capture_output=True,
        text=True,
        encoding="utf-8",
        timeout=30,
        check=False,
    )
    if proc.returncode != 0:
        raise AssertionError(
            f"{entry.name} exited {proc.returncode}: stderr={proc.stderr!r}"
        )
    return [
        json.loads(line) for line in proc.stdout.splitlines() if line.strip()
    ]


class CatalogValidationTests(unittest.TestCase):
    def test_index_schema_and_hashes_match_disk(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertEqual(index["schema"], 1)
        self.assertEqual(index["name"], "official")
        self.assertEqual(
            set(index["apps"]),
            set(APP_ENTRYPOINTS) | DECLARATIVE_GUARD_APPS | PURE_SKILL_APPS,
        )
        self.assertEqual(len(APP_ENTRYPOINTS), 34)
        self.assertEqual(len(DECLARATIVE_GUARD_APPS), 5)
        self.assertEqual(len(PURE_SKILL_APPS), 6)
        self.assertTrue(
            all(path.suffix == ".go" and path.is_file() for path in APP_ENTRYPOINTS.values()),
            "Every catalog app entrypoint must be a Go main.go file",
        )

        self.assertEqual(index["default_harness"], "antigravity")
        for req_app in ("antigravity", "claude-code", "cursor", "github-issues", "diff-budget", "pr-policy"):
            self.assertIn(req_app, index["apps"])

        for name, entry in index["apps"].items():
            app_json_path = REPO_ROOT / "apps" / name / "app.json"
            self.assertTrue(app_json_path.is_file(), app_json_path)
            self.assertNotIn(b"\r\n", app_json_path.read_bytes(), f"{name}/app.json must use LF")
            self.assertEqual(entry["manifest_sha256"], _sha256(app_json_path))
            self.assertEqual(entry["api_version"], 1)
            manifest = json.loads(app_json_path.read_text(encoding="utf-8"))
            self.assertEqual(entry["version"], manifest["version"])
            self.assertEqual(entry["kind"], manifest["kind"])
            self.assertIn(entry["kind"], manifest["provides"])
            self.assertEqual(entry["provides"], manifest["provides"])
            self.assertEqual(entry.get("aliases", []), manifest.get("aliases", []))
            self.assertIsInstance(entry.get("default"), bool, f"{name}: index default flag must be bool")
            self.assertIsInstance(entry.get("required"), bool, f"{name}: index required flag must be bool")
            self.assertEqual(entry["default"], bool(manifest.get("default", False)), name)
            self.assertEqual(entry["required"], bool(manifest.get("required", False)), name)
            self.assertEqual(entry["summary"], manifest["summary"])
            self.assertEqual(entry["tags"], manifest["tags"])
            self.assertTrue(entry["tags"])
            self.assertEqual(entry["readme"], f"apps/{name}/README.md")
            self.assertTrue((REPO_ROOT / entry["readme"]).is_file())
            self.assertEqual(
                entry["prerequisites"], manifest["agent"]["prerequisites"]
            )
            if name in DECLARATIVE_GUARD_APPS | PURE_SKILL_APPS:
                self.assertEqual(entry["artifacts"], {}, f"{name} must have empty artifacts")
            else:
                self.assertEqual(set(entry["artifacts"]), set(PLATFORMS))
            entry_files = entry.get("files", {})
            for doc_name in ("AGENTS.md", "SKILL.md"):
                doc_path = REPO_ROOT / "apps" / name / doc_name
                if doc_path.is_file():
                    self.assertNotIn(b"\r\n", doc_path.read_bytes(), f"{name}/{doc_name} must use LF")
                    self.assertEqual(entry_files.get(doc_name), _sha256(doc_path))

        preset_files = sorted((REPO_ROOT / "presets").glob("*/preset.json"))
        self.assertEqual(list((REPO_ROOT / "presets").glob("*.json")), [])
        self.assertEqual(
            set(index["presets"]), {p.parent.name for p in preset_files}
        )
        for p_path in preset_files:
            name = p_path.parent.name
            readme_path = p_path.parent / "README.md"
            self.assertTrue(readme_path.is_file(), f"missing README.md in presets/{name}")
            self.assertNotIn(b"\r\n", p_path.read_bytes(), f"presets/{name}/preset.json must use LF")
            preset_data = json.loads(p_path.read_text(encoding="utf-8"))
            meta = index["presets"][name]
            self.assertEqual(meta["sha256"], _sha256(p_path))
            self.assertEqual(preset_data.get("version"), 4, f"presets/{name}/preset.json must use version 4")
            self.assertNotIn("pr_gate_required", preset_data, f"presets/{name}/preset.json must omit pr_gate_required")
            self.assertEqual(meta["version"], 4)
            self.assertEqual(meta["tags"], preset_data["tags"])
            self.assertTrue(meta["tags"])
            self.assertEqual(meta["readme"], f"presets/{name}/README.md")
            self.assertTrue((REPO_ROOT / meta["readme"]).is_file())
            self.assertTrue(meta["url"].endswith(f"/presets/{name}/preset.json"))

    def test_every_app_json_schema_and_portable_config_example(self) -> None:
        for name in sorted(set(APP_ENTRYPOINTS) | DECLARATIVE_GUARD_APPS | PURE_SKILL_APPS):
            app_dir = REPO_ROOT / "apps" / name
            self.assertTrue((app_dir / "README.md").is_file(), f"missing README in {name}")
            if name in AGENT_FACING_APPS:
                agents_path = app_dir / "AGENTS.md"
                self.assertTrue(agents_path.is_file(), f"missing AGENTS.md in {name}")
                agents_raw = agents_path.read_bytes()
                self.assertNotIn(b"\r\n", agents_raw, f"{name}/AGENTS.md must use LF")
                agents_text = agents_raw.decode("utf-8")
                self.assertTrue(agents_text.strip(), f"empty AGENTS.md in {name}")
                self.assertNotIn("trigger: always_on", agents_text)
                self.assertNotIn("alwaysApply:", agents_text)
            manifest = json.loads((app_dir / "app.json").read_text(encoding="utf-8"))
            self.assertEqual(manifest["schema"], 1)
            self.assertEqual(manifest["name"], name)
            self.assertEqual(manifest["api_version"], 1)
            self.assertTrue(manifest["provides"])
            self.assertTrue(set(manifest["provides"]).issubset(VALID_PROVIDES))
            self.assertIn(manifest["kind"], manifest["provides"])
            self.assertIsInstance(manifest["tags"], list)
            self.assertTrue(manifest["tags"])
            for tag in manifest["tags"]:
                self.assertRegex(tag, build_index.TAG_RE)
            self.assertTrue(manifest["summary"].strip())

            agent = manifest["agent"]
            self.assertTrue(isinstance(agent["when_to_use"], str) and agent["when_to_use"].strip())
            self.assertIsInstance(agent["prerequisites"], list)
            self.assertIsInstance(agent["options_schema"], dict)
            cfg = agent["config_example"]
            self.assertIsInstance(cfg, dict)
            self.assertEqual(cfg.get("version"), 4, f"{name}: config_example.version must be 4")
            self.assertNotIn("pr_gate_required", cfg, f"{name}: config_example must omit pr_gate_required")

            if name == "local-worktree":
                protected = (manifest.get("guard") or {}).get("protected_paths") or []
                self.assertNotIn(".delivery-gate/**", protected)
            if name == "pr-policy":
                self.assertEqual(
                    manifest["option_weakening"]["honor_body_manual_directive"],
                    "false",
                )

            # Zero URLs and zero absolute/home paths in config_example
            for text in _walk_strings(cfg):
                self.assertFalse(URL_SCHEME_RE.search(text), f"{name}: URL in {text!r}")
                self.assertFalse(HOME_PATH_RE.search(text), f"{name}: path in {text!r}")
                self.assertFalse(text.startswith("/"), f"{name}: leading slash in {text!r}")
                self.assertNotIn("..", text.split("/"), f"{name}: traversal in {text!r}")

            # Identifier validation on config_example fields
            if "workspace" in cfg:
                self.assertRegex(cfg["workspace"]["kind"], IDENT_RE)
            if "forge" in cfg:
                self.assertRegex(cfg["forge"]["kind"], IDENT_RE)
            for tr in cfg.get("trackers", []):
                self.assertRegex(tr["kind"], IDENT_RE)
            for hk in cfg.get("hooks", []):
                self.assertRegex(hk["app"], IDENT_RE)
                self.assertRegex(hk["action"], IDENT_RE)
            for inst_id, app_cfg in (cfg.get("apps") or {}).items():
                self.assertRegex(inst_id, IDENT_RE)
                if isinstance(app_cfg, Mapping):
                    if "app" in app_cfg:
                        self.assertRegex(app_cfg["app"], IDENT_RE)
                    for hk in app_cfg.get("hooks", []):
                        if "app" in hk:
                            self.assertRegex(hk["app"], IDENT_RE)
                        self.assertRegex(hk["action"], IDENT_RE)
            for pr in cfg.get("presets", []):
                self.assertRegex(pr["app"], IDENT_RE)
                self.assertRegex(pr["name"], IDENT_RE)

    def test_github_auto_review_preset_excludes_human_approval(self) -> None:
        preset = json.loads(
            (REPO_ROOT / "presets" / "github-auto-review" / "preset.json").read_text(encoding="utf-8")
        )
        self.assertEqual(preset["version"], 4)
        self.assertIn({"app": "official", "name": "github-default"}, preset.get("presets", []))
        self.assertIn({"app": "official", "name": "auto-review"}, preset.get("presets", []))
        self.assertIn("deprecated", preset.get("tags", []))
        self.assertNotIn("human-approval", preset.get("apps", {}))
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertIn("auto-review", index["presets"]["github-auto-review"]["requires_apps"])
        self.assertNotIn("human-approval", index["presets"]["github-auto-review"]["requires_apps"])

    def test_apps_have_zero_core_or_adapters_imports(self) -> None:
        for name, entry in APP_ENTRYPOINTS.items():
            src = entry.read_text(encoding="utf-8")
            self.assertNotIn("from core", src, name)
            self.assertNotIn("import core", src, name)
            self.assertNotIn("from adapters", src, name)
            self.assertNotIn("import adapters", src, name)

    def test_every_app_subprocess_stdio_lifecycle_and_role_methods(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            role_calls: dict[str, tuple[str, dict[str, Any]]] = {
                "starter": ("action.describe", {}),
                "local-worktree": ("workspace.resolve_project_root", {"raw_path": "."}),
                "github": (
                    "guard.eval",
                    {"command_tokens": ["gh", "pr", "merge"], "tool_name": "run_command"},
                ),
                "github-issues": (
                    "tracker.extract_refs",
                    {"text": "Fixes acme/demo#12", "options": {"repos": ["acme/demo"]}},
                ),
                "linear": (
                    "tracker.extract_refs",
                    {"text": "Fixes ENG-42", "options": {"teams": ["ENG"]}},
                ),
                "agent-devcontainers-orchestrator": ("workspace.resolve_project_root", {"raw_path": "/projects/demo"}),
                "auto-review": (
                    "reviewer.format_rollup_bypass_marker",
                    {"head_sha": "a" * 40, "slice_count": 2},
                ),
                "check-run": (
                    "reviewer.evaluate",
                    {
                        "pr": {
                            "checks": [
                                {"name": "ci", "status": "completed", "conclusion": "success"}
                            ]
                        },
                        "context": {},
                    },
                ),
                "diff-budget": (
                    "action.run",
                    {
                        "action": "check",
                        "diff_text": "--- a/a.py\n+++ b/a.py\n@@ -1 +1 @@\n+x = 1\n",
                    },
                ),
                "pr-policy": (
                    "reviewer.evaluate",
                    {
                        "pr": {
                            "body": "summary",
                            "base_ref": "main",
                            "head_ref": "feat/x",
                            "labels": [],
                            "changed_files": [],
                        },
                        "context": {"finding_commits": []},
                    },
                ),
                "human-approval": (
                    "reviewer.evaluate",
                    {
                        "pr": {
                            "author": "alice",
                            "head_sha": "a" * 40,
                            "reviews": [
                                {"author": "bob", "state": "APPROVED", "commit_oid": "a" * 40}
                            ],
                        },
                        "context": {"head_sha": "a" * 40},
                    },
                ),
                "task-spec": (
                    "reviewer.evaluate",
                    {
                        "pr": {
                            "body": "## Problem\nFix bug.\n\n## Boundaries\nOnly parser.\n\n## Acceptance Criteria\n- [ ] ok\n"
                        },
                        "context": {},
                    },
                ),
                "test-writer": (
                    "reviewer.format_rollup_bypass_marker",
                    {"head_sha": "a" * 40, "slice_count": 2},
                ),
                "pr-auto-assign": (
                    "action.run",
                    {"action": "assign", "event": {"read_only": True}},
                ),
                "local-checkout-sync": (
                    "action.run",
                    {"action": "sync", "event": {"read_only": True}},
                ),
                "release-receipt-gate": (
                    "action.describe",
                    {},
                ),
                "breaker-auto-park": (
                    "action.run",
                    {"action": "park_on_breaker", "event": {"read_only": True}},
                ),
                "staging-workflow": (
                    "action.run",
                    {
                        "action": "staging_check",
                        "args": {"repo": "acme/demo", "branch": "staging/test", "default_branch": "main"},
                    },
                ),
                "downstream-remind": (
                    "action.run",
                    {
                        "action": "remind",
                        "event": {
                            "changed_files": ["api/v1.json"],
                            "options": {"when_any_files_match": ["api/**"], "message": "check dependents"},
                        },
                    },
                ),
                "antigravity": (
                    "harness.status",
                    {"target_dir": str(tmp_path / "missing-plugin"), "delivery_gate_bin": "delivery-gate"},
                ),
                "claude-code": (
                    "harness.status",
                    {"target_dir": str(tmp_path / "missing-claude"), "delivery_gate_bin": "delivery-gate"},
                ),
                "osv-pkg-guard": (
                    "guard.eval",
                    {
                        "tool_name": "run_command",
                        "tokens": ["npm", "test"],
                        "args": {"command": "npm test"},
                        "context": {"cwd": str(tmp_path), "state_dir": str(tmp_path)},
                        "options": {},
                    },
                ),
                "cursor": (
                    "harness.status",
                    {"target_dir": str(tmp_path / "missing-cursor"), "delivery_gate_bin": "delivery-gate"},
                ),
                "untrusted-repo-guard": (
                    "guard.eval",
                    {"tool_name": "Bash", "args": {"command": "git status"}, "tokens": ["git", "status"]},
                ),
                "host-node-guard": (
                    "guard.eval",
                    {
                        "tool_name": "Bash",
                        "tokens": ["node", "--version"],
                        "args": {"command": "node --version"},
                    },
                ),
                "socket-pkg-guard": (
                    "guard.eval",
                    {
                        "tool_name": "Bash",
                        "tokens": ["npm", "test"],
                        "args": {"command": "npm test"},
                    },
                ),
                "ai-config-guard": (
                    "guard.eval",
                    {
                        "tool_name": "write_file",
                        "args": {
                            "Path": "AGENTS.md",
                            "Content": "# Rules\nClean text.\n",
                        },
                    },
                ),
                "host-shell-exec-guard": (
                    "guard.eval",
                    {
                        "tool_name": "bash",
                        "args": {"command": "git status"},
                    },
                ),
                "lockfile-integrity-guard": (
                    "guard.eval",
                    {
                        "tool_name": "write_file",
                        "args": {
                            "Path": ".npmrc",
                            "Content": "registry=https://registry.npmjs.org/\n",
                        },
                    },
                ),
                "archive-ingress-guard": (
                    "guard.eval",
                    {
                        "tool_name": "bash",
                        "args": {"command": "echo ok"},
                    },
                ),
                "destructive-cmd-guard": (
                    "guard.eval",
                    {
                        "tool_name": "bash",
                        "args": {"command": "git status"},
                    },
                ),
                "git-push-guard": (
                    "guard.eval",
                    {
                        "tool_name": "run_command",
                        "tokens": ["git", "push", "origin", "feat/x"],
                        "context": {"branch": "feat/x"},
                    },
                ),
                "host-tools-guard": (
                    "guard.eval",
                    {
                        "tool_name": "bash",
                        "args": {"command": "git status"},
                    },
                ),
                "shell-harness": (
                    "harness.status",
                    {},
                ),
            }
            for name, entry in APP_ENTRYPOINTS.items():
                method, params = role_calls[name]
                resps = _rpc_subprocess(
                    entry,
                    [
                        {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": name}},
                        {"api_version": 1, "id": 2, "method": method, "params": params},
                        {"api_version": 1, "id": 3, "method": "shutdown", "params": {}},
                    ],
                )
                self.assertEqual(len(resps), 3, name)
                self.assertTrue(all(r["ok"] for r in resps), (name, resps))
                self.assertEqual(resps[0]["result"]["name"], name)
                self.assertIn(resps[2]["result"], ({"ok": True}, {"stopped": True}), (name, resps[2]))

    def test_build_index_check_passes_and_is_deterministic(self) -> None:
        first = build_index.render_index(build_index.compile_index(REPO_ROOT))
        second = build_index.render_index(build_index.compile_index(REPO_ROOT))
        self.assertEqual(first, second)
        ok, message = build_index.check_index(REPO_ROOT)
        self.assertTrue(ok, message)
        proc = subprocess.run(
            [sys.executable, str(REPO_ROOT / "scripts" / "build_index.py"), "--check"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_build_index_detects_drift_and_missing_readme(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            build_index.write_index(copy_root)

            ok, _ = build_index.check_index(copy_root)
            self.assertTrue(ok)

            # Mutate index.json to simulate manual drift.
            drifted = json.loads((copy_root / "index.json").read_text(encoding="utf-8"))
            drifted["apps"]["starter"]["summary"] = "Drifted summary."
            (copy_root / "index.json").write_bytes((json.dumps(drifted, indent=2) + "\n").encode("utf-8"))

            ok_after, diff_msg = build_index.check_index(copy_root)
            self.assertFalse(ok_after)
            self.assertIn("out of sync", diff_msg)
            self.assertIn("Drifted summary.", diff_msg)
            self.assertEqual(build_index.main(["--check", "--root", str(copy_root)]), 1)

            # Removing a preset README.md must fail compilation.
            (copy_root / "presets" / "github-strict" / "README.md").unlink()
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

    def test_build_index_validates_metadata_and_app_readme(self) -> None:
        def _copy_repo(tmp: str) -> Path:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            return copy_root

        # Missing app tags must fail compilation.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _copy_repo(tmp)
            app_json = copy_root / "apps" / "starter" / "app.json"
            data = json.loads(app_json.read_text(encoding="utf-8"))
            data.pop("tags")
            app_json.write_bytes((json.dumps(data, indent=2) + "\n").encode("utf-8"))
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        # Missing preset tags must fail compilation.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _copy_repo(tmp)
            preset_json = copy_root / "presets" / "github-strict" / "preset.json"
            data = json.loads(preset_json.read_text(encoding="utf-8"))
            data["tags"] = []
            preset_json.write_bytes((json.dumps(data, indent=2) + "\n").encode("utf-8"))
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        # Missing or mismatched app kind must fail compilation.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _copy_repo(tmp)
            app_json = copy_root / "apps" / "starter" / "app.json"
            data = json.loads(app_json.read_text(encoding="utf-8"))
            data["kind"] = "forge"
            app_json.write_bytes((json.dumps(data, indent=2) + "\n").encode("utf-8"))
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        # Empty app summary must fail compilation.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _copy_repo(tmp)
            app_json = copy_root / "apps" / "starter" / "app.json"
            data = json.loads(app_json.read_text(encoding="utf-8"))
            data["summary"] = "   "
            app_json.write_bytes((json.dumps(data, indent=2) + "\n").encode("utf-8"))
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

            # Missing app README.md must fail compilation.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _copy_repo(tmp)
            (copy_root / "apps" / "starter" / "README.md").unlink()
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        # Forbidden app-to-app inheritance keys must fail compilation.
        for bad_key in ("extends", "dependencies", "requires_apps"):
            with tempfile.TemporaryDirectory() as tmp:
                copy_root = _copy_repo(tmp)
                app_json = copy_root / "apps" / "starter" / "app.json"
                data = json.loads(app_json.read_text(encoding="utf-8"))
                data[bad_key] = ["pr-auto-assign"]
                app_json.write_bytes((json.dumps(data, indent=2) + "\n").encode("utf-8"))
                with self.assertRaises(ValueError, msg=bad_key):
                    build_index.compile_index(copy_root)

    def test_requires_apps_includes_all_reviewers_and_transitive_presets(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertEqual(
            set(index["presets"]["github-human-review"]["requires_apps"]),
            {"github", "check-run", "pr-policy", "git-push-guard", "human-approval"},
        )
        self.assertEqual(
            set(index["presets"]["github-auto-review"]["requires_apps"]),
            {"github", "check-run", "pr-policy", "git-push-guard", "auto-review"},
        )
        self.assertEqual(
            set(index["presets"]["github-strict"]["requires_apps"]),
            {"github", "check-run", "pr-policy", "git-push-guard", "pr-slicing", "diff-budget", "test-writer"},
        )
        self.assertEqual(
            set(index["presets"]["agent-devcontainers-github"]["requires_apps"]),
            {
                "agent-devcontainers-orchestrator",
                "github",
                "pr-policy",
                "host-barrier",
                "coordinator-barrier",
                "local-checkout-sync",
            },
        )

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            composed_dir = copy_root / "presets" / "composed-strict"
            composed_dir.mkdir()
            (composed_dir / "README.md").write_bytes(
                b"# composed-strict\n\nCompose base presets transitively.\n"
            )
            composed_preset = {
                "version": 4,
                "tags": ["composed", "strict"],
                "presets": [
                    {"app": "official", "name": "agent-devcontainers-github"},
                    {"app": "official", "name": "github-human-review"},
                ],
                "roles": {"tracker": {"enabled": False}},
                "apps": {
                    "pr-auto-assign": {
                        "hooks": [
                            {
                                "id": "pr-auto-assign",
                                "stage": "open_pr",
                                "when": "after",
                                "mode": "sync",
                                "action": "assign",
                            }
                        ]
                    },
                    "disabled-starter": {"app": "starter", "enabled": False},
                    "github-issues": {"enabled": True},
                },
                "path_rules": [
                    {
                        "name": "docs-only",
                        "when_all_files_match": ["*.md"],
                        "apps": {"test-writer": {"enabled": False}},
                        "roles": {"reviewer": {"enabled": False}},
                    },
                    {
                        "name": "extra-downstream-remind",
                        "when_all_files_match": ["src/**"],
                        "apps": {"downstream-remind": {}},
                    },
                ],
            }
            (composed_dir / "preset.json").write_bytes(
                (json.dumps(composed_preset, indent=2) + "\n").encode("utf-8")
            )
            compiled = build_index.compile_index(copy_root)
            self.assertEqual(
                set(compiled["presets"]["composed-strict"]["requires_apps"]),
                {
                    "agent-devcontainers-orchestrator",
                    "github",
                    "host-barrier",
                    "coordinator-barrier",
                    "local-checkout-sync",
                    "check-run",
                    "pr-policy",
                    "git-push-guard",
                    "human-approval",
                    "pr-auto-assign",
                    "github-issues",
                    "downstream-remind",
                },
            )

            # roles.<role>.enabled: false disables prior-layer apps providing that role.
            override_dir = copy_root / "presets" / "no-tracker"
            override_dir.mkdir()
            (override_dir / "README.md").write_bytes(b"# no-tracker\n\nDisable inherited tracker.\n")
            (override_dir / "preset.json").write_bytes(
                (
                    json.dumps(
                        {
                            "version": 4,
                            "tags": ["composed"],
                            "presets": [{"app": "official", "name": "composed-strict"}],
                            "roles": {"tracker": {"enabled": False}},
                        }
                    )
                    + "\n"
                ).encode("utf-8")
            )
            compiled_no_tr = build_index.compile_index(copy_root)
            self.assertNotIn("github-issues", compiled_no_tr["presets"]["no-tracker"]["requires_apps"])

            # Cycles in same-catalog presets must fail compilation.
            cycle_a = copy_root / "presets" / "cycle-a"
            cycle_b = copy_root / "presets" / "cycle-b"
            cycle_a.mkdir()
            cycle_b.mkdir()
            (cycle_a / "README.md").write_bytes(b"# cycle-a\n\nCycle test.\n")
            (cycle_b / "README.md").write_bytes(b"# cycle-b\n\nCycle test.\n")
            (cycle_a / "preset.json").write_bytes(
                (json.dumps({"version": 4, "tags": ["cycle"], "presets": [{"app": "official", "name": "cycle-b"}]}) + "\n").encode("utf-8")
            )
            (cycle_b / "preset.json").write_bytes(
                (json.dumps({"version": 4, "tags": ["cycle"], "presets": [{"app": "official", "name": "cycle-a"}]}) + "\n").encode("utf-8")
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

    def test_build_index_rejects_v2_keys_in_v3_preset_and_crlf_agents_md(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            bad_preset = copy_root / "presets" / "github-human-review" / "preset.json"
            bad_preset.write_bytes(
                (json.dumps({"version": 4, "tags": ["bad"], "gates": {"reviewers": []}}) + "\n").encode("utf-8")
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            (copy_root / "apps" / "starter" / "AGENTS.md").write_bytes(b"# starter\r\n\r\nCRLF.\r\n")
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

    def test_presets_have_no_legacy_test_agent_required_or_dev_slots(self) -> None:
        for preset_path in sorted((REPO_ROOT / "presets").glob("*/preset.json")):
            text = preset_path.read_text(encoding="utf-8")
            self.assertNotIn("test_agent_required", text, preset_path)
            self.assertNotIn("dev-slots", text, preset_path)
        for readme_path in sorted((REPO_ROOT / "presets").glob("*/README.md")):
            text = readme_path.read_text(encoding="utf-8")
            self.assertNotIn("test_agent_required", text, readme_path)
            self.assertNotIn("dev-slots", text, readme_path)

    def test_sync_release_checksums_updates_checksums_and_manifest_hashes(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            sums_file = Path(tmp) / "SHA256SUMS.txt"
            digest = "f" * 64
            lines = []
            for app_json in sorted((copy_root / "apps").glob("*/app.json")):
                app_name = app_json.parent.name
                manifest = json.loads(app_json.read_text(encoding="utf-8"))
                for plat in sorted(manifest.get("artifacts", {})):
                    ext = "zip" if plat.startswith("windows") else "tar.gz"
                    lines.append(f"{digest}  {app_name}-0.2.0-{plat}.{ext}")
            sums_file.write_text("\n".join(lines) + "\n", encoding="utf-8")

            sync_release_checksums.sync_release_checksums(
                copy_root,
                tag="v0.2.0",
                checksums_path=sums_file,
                repo="acme/apps",
            )
            updated_idx = json.loads((copy_root / "index.json").read_text(encoding="utf-8"))
            starter_art = updated_idx["apps"]["starter"]["artifacts"]["linux-amd64"]
            self.assertEqual(starter_art["sha256"], digest)
            self.assertIn("/v0.2.0/starter-0.2.0-linux-amd64.tar.gz", starter_art["url"])
            self.assertEqual(
                updated_idx["apps"]["starter"]["manifest_sha256"],
                _sha256(copy_root / "apps" / "starter" / "app.json"),
            )
            ok, msg = build_index.check_index(copy_root, repo="acme/apps")
            self.assertTrue(ok, msg)

    @staticmethod
    def _iter_preset_hooks(preset: Mapping[str, Any]):
        for hk in preset.get("hooks", ()):
            if isinstance(hk, Mapping):
                yield None, hk
        for inst_id, app_cfg in (preset.get("apps") or {}).items():
            if isinstance(app_cfg, Mapping):
                app_name = str(app_cfg.get("app") or inst_id)
                for hk in app_cfg.get("hooks", ()):
                    if isinstance(hk, Mapping):
                        yield app_name, hk
        for rule in preset.get("path_rules", ()):
            if not isinstance(rule, Mapping):
                continue
            for hk in rule.get("hooks", ()):
                if isinstance(hk, Mapping):
                    yield None, hk
            for inst_id, app_cfg in (rule.get("apps") or {}).items():
                if isinstance(app_cfg, Mapping):
                    app_name = str(app_cfg.get("app") or inst_id)
                    for hk in app_cfg.get("hooks", ()):
                        if isinstance(hk, Mapping):
                            yield app_name, hk

    def test_index_defaults_use_minimal_github_default_catalog(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertEqual(index["default_presets"], ["github-default"])
        self.assertEqual(index["required_apps"], ["engine-self-protection"])
        self.assertEqual(
            index["default_apps"],
            ["engine-self-protection", "github", "check-run", "pr-policy", "git-push-guard"],
        )
        self.assertEqual(index["default_harness"], "antigravity")

        compiled = build_index.compile_index(REPO_ROOT)
        self.assertEqual(compiled["default_presets"], ["github-default"])
        self.assertEqual(compiled["required_apps"], ["engine-self-protection"])
        self.assertEqual(
            compiled["default_apps"],
            ["engine-self-protection", "github", "check-run", "pr-policy", "git-push-guard"],
        )
        self.assertEqual(compiled["default_harness"], "antigravity")

    def test_github_default_preset_requires_only_minimal_apps(self) -> None:
        preset_path = REPO_ROOT / "presets" / "github-default" / "preset.json"
        self.assertTrue(preset_path.is_file(), "missing presets/github-default/preset.json")
        preset = json.loads(preset_path.read_text(encoding="utf-8"))
        self.assertEqual(preset["version"], 4)

        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertIn("github-default", index["presets"])
        self.assertEqual(
            set(index["presets"]["github-default"]["requires_apps"]),
            {"github", "check-run", "pr-policy", "git-push-guard"},
        )

    def test_presets_have_no_implement_stage_hooks(self) -> None:
        preset = json.loads(
            (REPO_ROOT / "presets" / "github-strict" / "preset.json").read_text(encoding="utf-8")
        )
        hooks = list(self._iter_preset_hooks(preset))
        implement_hooks = [
            (app_name, hk) for app_name, hk in hooks if hk.get("stage") == "implement"
        ]
        self.assertEqual(implement_hooks, [], "github-strict has implement hooks")

    def test_public_presets_cleanup_f1a(self) -> None:
        expected_presets = {
            "agent-devcontainers-github",
            "auto-review",
            "github-auto-review",
            "github-default",
            "github-human-review",
            "github-strict",
            "host-security-basic",
            "host-security-strict",
            "human-review",
            "local-worktree-github",
            "pr-slicing",
            "strict-gates",
        }
        on_disk = {p.parent.name for p in (REPO_ROOT / "presets").glob("*/preset.json")}
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertEqual(on_disk, expected_presets)
        self.assertEqual(set(index["presets"]), expected_presets)
        for removed in ("base-security", "strict-code-gates", "github-reviewers", "github-autoreview", "tdd-executors"):
            self.assertFalse((REPO_ROOT / "presets" / removed).exists(), f"presets/{removed} must be removed")
            self.assertNotIn(removed, index["presets"], f"{removed} must not be in index.json")

        strict = json.loads(
            (REPO_ROOT / "presets" / "github-strict" / "preset.json").read_text(encoding="utf-8")
        )
        self.assertEqual(strict["version"], 4)
        self.assertEqual(
            strict.get("presets"),
            [
                {"app": "official", "name": "github-default"},
                {"app": "official", "name": "pr-slicing"},
            ],
        )
        self.assertIn("test-writer", strict["apps"])
        self.assertEqual(strict["apps"]["pr-policy"]["max_review_rejections"], 3)

    def test_slice_d_store_cleanup_and_docs(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        for removed in ("executors", "self-review"):
            self.assertFalse((REPO_ROOT / "apps" / removed).exists(), f"apps/{removed} must be deleted")
            self.assertNotIn(removed, index["apps"], f"{removed} must not appear in index.json")

        pr_policy_agents = (REPO_ROOT / "apps" / "pr-policy" / "AGENTS.md").read_text(encoding="utf-8")
        for token in ("merge_policy", "auto", "manual", "NEEDS_OWNER", "gate_merge"):
            self.assertIn(token, pr_policy_agents)

        tw_skill = REPO_ROOT / "apps" / "test-writer" / "SKILL.md"
        self.assertTrue(tw_skill.is_file(), "apps/test-writer/SKILL.md must exist")
        tw_skill_text = tw_skill.read_text(encoding="utf-8")
        tw_agents_text = (REPO_ROOT / "apps" / "test-writer" / "AGENTS.md").read_text(encoding="utf-8")
        for text in (tw_skill_text, tw_agents_text):
            self.assertIn("Acceptance Criteria", text)
            self.assertIn("implementer", text)
            self.assertIn("orchestrator", text)

        ag_agents = (REPO_ROOT / "apps" / "antigravity" / "bundle" / "rules" / "AGENTS.md").read_text(encoding="utf-8")
        for verdict in ("NEEDS_OWNER", "CIRCUIT_BREAKER", "PR_TOO_LARGE", "BLOCKED_INFRA"):
            self.assertIn(verdict, ag_agents)
        self.assertIn("plain language", ag_agents.lower())

    def test_all_app_skill_docs_have_valid_yaml_frontmatter(self) -> None:
        skill_paths = sorted((REPO_ROOT / "apps").glob("*/SKILL.md"))
        self.assertTrue(skill_paths, "expected at least one apps/*/SKILL.md file")
        for skill_path in skill_paths:
            rel = skill_path.relative_to(REPO_ROOT).as_posix()
            text = skill_path.read_text(encoding="utf-8")
            self.assertTrue(text.startswith("---\n"), f"{rel} must start with YAML frontmatter delimiter '---'")
            end_idx = text.find("\n---\n", 4)
            self.assertNotEqual(end_idx, -1, f"{rel} must close YAML frontmatter with '---'")
            fm_lines = text[4:end_idx].splitlines()
            fields: dict[str, str] = {}
            i = 0
            while i < len(fm_lines):
                line = fm_lines[i]
                match = re.match(r"^([A-Za-z0-9_-]+):\s*(.*)$", line)
                if match:
                    key, val = match.group(1), match.group(2).strip()
                    if val in (">-", ">", "|-", "|"):
                        block_lines: list[str] = []
                        j = i + 1
                        while j < len(fm_lines) and (fm_lines[j].startswith((" ", "\t")) or fm_lines[j] == ""):
                            if fm_lines[j].strip():
                                block_lines.append(fm_lines[j].strip())
                            j += 1
                        fields[key] = " ".join(block_lines).strip()
                        i = j
                        continue
                    fields[key] = val.strip("\"'")
                i += 1
            self.assertTrue(fields.get("name"), f"{rel} frontmatter must define a non-empty 'name'")
            self.assertTrue(fields.get("description"), f"{rel} frontmatter must define a non-empty 'description'")

    def test_github_human_review_preset_inherits_github_default_and_human_review(self) -> None:
        preset = json.loads(
            (REPO_ROOT / "presets" / "github-human-review" / "preset.json").read_text(encoding="utf-8")
        )
        self.assertEqual(preset["version"], 4)
        self.assertIn({"app": "official", "name": "github-default"}, preset.get("presets", []))
        self.assertIn({"app": "official", "name": "human-review"}, preset.get("presets", []))
        self.assertIn("deprecated", preset.get("tags", []))

    def test_slice3_decoupled_review_presets_and_github_v2(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))

        # apps/github v2.1.0 manifest contract
        gh_manifest = json.loads(
            (REPO_ROOT / "apps" / "github" / "app.json").read_text(encoding="utf-8")
        )
        self.assertEqual(gh_manifest.get("version"), "2.1.0")
        self.assertEqual(gh_manifest.get("min_engine_version"), "3.2.0")
        self.assertEqual(gh_manifest.get("scopes"), ["project"])
        self.assertEqual(gh_manifest.get("provides"), ["forge", "guard"])
        self.assertEqual((gh_manifest.get("guard") or {}).get("trigger_commands"), ["gh"])
        gh_props = (gh_manifest.get("agent") or {}).get("options_schema", {}).get("properties", {})
        for removed in ("protect_workflows", "protected_branch_globs", "gh_guard"):
            self.assertNotIn(removed, gh_props)
            self.assertNotIn(removed, gh_manifest.get("option_weakening") or {})
        self.assertIn("cli_guard", gh_props)
        self.assertEqual(
            ((gh_manifest.get("option_weakening") or {}).get("cli_guard") or {}).get("mode"),
            "object",
        )

        # New forge-agnostic presets: auto-review, human-review, strict-gates.
        for name in ("auto-review", "human-review", "strict-gates"):
            p_path = REPO_ROOT / "presets" / name / "preset.json"
            r_path = REPO_ROOT / "presets" / name / "README.md"
            self.assertTrue(p_path.is_file(), f"missing presets/{name}/preset.json")
            self.assertTrue(r_path.is_file(), f"missing presets/{name}/README.md")
            self.assertIn(name, index["presets"])
            self.assertNotIn(
                "github",
                index["presets"][name]["requires_apps"],
                f"{name} must be forge-agnostic (no github dependency)",
            )

        auto_review = json.loads(
            (REPO_ROOT / "presets" / "auto-review" / "preset.json").read_text(encoding="utf-8")
        )
        self.assertEqual(auto_review["version"], 4)
        self.assertIs(auto_review["apps"]["auto-review"].get("allow_neutral"), True)
        self.assertNotIn("allow_skipped_low_risk", json.dumps(auto_review))
        self.assertEqual(index["presets"]["auto-review"]["requires_apps"], ["auto-review"])

        human_review = json.loads(
            (REPO_ROOT / "presets" / "human-review" / "preset.json").read_text(encoding="utf-8")
        )
        self.assertEqual(human_review["version"], 4)
        self.assertIn("human-approval", human_review["apps"])
        self.assertEqual(index["presets"]["human-review"]["requires_apps"], ["human-approval"])

        strict_gates = json.loads(
            (REPO_ROOT / "presets" / "strict-gates" / "preset.json").read_text(encoding="utf-8")
        )
        self.assertEqual(strict_gates["version"], 4)
        self.assertIn({"app": "official", "name": "pr-slicing"}, strict_gates.get("presets", []))
        self.assertEqual(strict_gates["apps"]["pr-policy"].get("max_review_rejections"), 3)
        self.assertIn("test-writer", strict_gates["apps"])
        self.assertEqual(
            set(index["presets"]["strict-gates"]["requires_apps"]),
            {"pr-slicing", "diff-budget", "pr-policy", "test-writer"},
        )

        # Depth-2 deprecated aliases: github-auto-review, github-human-review, github-strict.
        def _preset_depth(preset_name: str) -> int:
            data = json.loads(
                (REPO_ROOT / "presets" / preset_name / "preset.json").read_text(encoding="utf-8")
            )
            parents = [p["name"] for p in data.get("presets", []) if p.get("app") == "official"]
            if not parents:
                return 1
            return 1 + max(_preset_depth(p) for p in parents)

        for alias in ("github-auto-review", "github-human-review", "github-strict"):
            alias_data = json.loads(
                (REPO_ROOT / "presets" / alias / "preset.json").read_text(encoding="utf-8")
            )
            alias_readme = (REPO_ROOT / "presets" / alias / "README.md").read_text(encoding="utf-8")
            self.assertIn("deprecated", alias_data.get("tags", []), alias)
            self.assertIn("deprecated", index["presets"][alias].get("tags", []), alias)
            self.assertIn("deprecated", alias_readme.lower(), f"{alias}/README.md must note deprecation")
            self.assertLessEqual(_preset_depth(alias), 2, f"{alias} must remain depth <= 2")

        gh_auto_text = (REPO_ROOT / "presets" / "github-auto-review" / "preset.json").read_text(encoding="utf-8")
        self.assertNotIn("allow_skipped_low_risk", gh_auto_text)

        gh_strict = json.loads(
            (REPO_ROOT / "presets" / "github-strict" / "preset.json").read_text(encoding="utf-8")
        )
        self.assertNotIn(
            {"app": "official", "name": "strict-gates"},
            gh_strict.get("presets", []),
            "github-strict must not inherit strict-gates (keep depth <= 2)",
        )
        self.assertEqual(
            gh_strict.get("presets"),
            [
                {"app": "official", "name": "github-default"},
                {"app": "official", "name": "pr-slicing"},
            ],
        )

        # github-default: includes git-push-guard and pr-policy.protected_paths.workflows.
        gh_default = json.loads(
            (REPO_ROOT / "presets" / "github-default" / "preset.json").read_text(encoding="utf-8")
        )
        self.assertIn("git-push-guard", gh_default.get("apps", {}))
        workflows_rule = (
            (gh_default.get("apps", {}).get("pr-policy") or {})
            .get("protected_paths", {})
            .get("workflows")
        )
        self.assertIsInstance(workflows_rule, dict, "github-default must set pr-policy.protected_paths.workflows")
        self.assertIn(".github/workflows/**", workflows_rule.get("globs", []))

        # agent-devcontainers-github and local-worktree-github: pr-policy.require_forge_approval = false.
        for ws_preset in ("agent-devcontainers-github", "local-worktree-github"):
            ws_data = json.loads(
                (REPO_ROOT / "presets" / ws_preset / "preset.json").read_text(encoding="utf-8")
            )
            pr_pol = (ws_data.get("apps") or {}).get("pr-policy") or {}
            self.assertIs(
                pr_pol.get("require_forge_approval"),
                False,
                f"{ws_preset} must set pr-policy.require_forge_approval: false",
            )

    def test_compile_index_propagates_migration_and_capabilities(self) -> None:
        compiled = build_index.compile_index(REPO_ROOT)
        for app_name in ("check-run", "pr-policy"):
            manifest = json.loads(
                (REPO_ROOT / "apps" / app_name / "app.json").read_text(encoding="utf-8")
            )
            self.assertEqual(compiled["apps"][app_name].get("migration"), manifest["migration"])
        for app_name in ("github-issues", "linear"):
            manifest = json.loads(
                (REPO_ROOT / "apps" / app_name / "app.json").read_text(encoding="utf-8")
            )
            self.assertEqual(
                compiled["apps"][app_name].get("capabilities"), manifest["capabilities"]
            )

        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        for app_name in ("check-run", "pr-policy"):
            manifest = json.loads(
                (REPO_ROOT / "apps" / app_name / "app.json").read_text(encoding="utf-8")
            )
            self.assertEqual(index["apps"][app_name].get("migration"), manifest["migration"])
        for app_name in ("github-issues", "linear"):
            manifest = json.loads(
                (REPO_ROOT / "apps" / app_name / "app.json").read_text(encoding="utf-8")
            )
            self.assertEqual(index["apps"][app_name].get("capabilities"), manifest["capabilities"])

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            app_json = copy_root / "apps" / "starter" / "app.json"
            manifest = json.loads(app_json.read_text(encoding="utf-8"))
            manifest["migration"] = {"legacy_role": "reviewer", "gate_keys": ["starter_gate"]}
            manifest["capabilities"] = ["custom_cap"]
            app_json.write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
            temp_compiled = build_index.compile_index(copy_root)
            self.assertEqual(
                temp_compiled["apps"]["starter"].get("migration"), manifest["migration"]
            )
            self.assertEqual(
                temp_compiled["apps"]["starter"].get("capabilities"), manifest["capabilities"]
            )

    def test_declarative_guard_triggers_and_needs_tickets(self) -> None:
        def _load_guard(app_name: str) -> dict[str, Any]:
            manifest = json.loads(
                (REPO_ROOT / "apps" / app_name / "app.json").read_text(encoding="utf-8")
            )
            g = manifest.get("guard")
            self.assertIsInstance(g, dict, app_name)
            return g

        ado_g = _load_guard("agent-devcontainers-orchestrator")
        self.assertIsInstance(ado_g.get("trigger_tools"), list)
        self.assertIn("slot_write", ado_g["trigger_tools"])
        self.assertIn("acquire", ado_g["trigger_tools"])
        self.assertIn("devcontainer-orchestrator", ado_g.get("trigger_commands", []))

        gh_g = _load_guard("github")
        self.assertIsInstance(gh_g.get("trigger_tools"), list)
        self.assertIn("gh", gh_g.get("trigger_commands", []))

        tw_g = _load_guard("test-writer")
        self.assertIn("slot_edit", tw_g.get("trigger_tools", []))
        self.assertIn("write_file", tw_g.get("trigger_tools", []))
        self.assertIn("slot_exec", tw_g.get("trigger_tools", []))
        self.assertIn("git", tw_g.get("trigger_commands", []))

        ghi_g = _load_guard("github-issues")
        self.assertIn("slot_edit", ghi_g.get("trigger_tools", []))
        self.assertIn("write_file", ghi_g.get("trigger_tools", []))
        self.assertIsInstance(ghi_g.get("trigger_commands"), list)

        ts_g = _load_guard("task-spec")
        self.assertIs(ts_g.get("needs_tickets"), True)
        self.assertIn("slot_edit", ts_g.get("trigger_tools", []))
        self.assertIn("invoke_subagent", ts_g.get("trigger_tools", []))
        self.assertIn("swarm", ts_g.get("trigger_tools", []))

    def test_antigravity_manifest_declares_exec_tools(self) -> None:
        manifest = json.loads(
            (REPO_ROOT / "apps" / "antigravity" / "app.json").read_text(encoding="utf-8")
        )
        self.assertEqual(manifest["guard"].get("exec_tools"), ["run_command"])

    def test_harness_manifests_declare_ro_tools_mcp_wrappers_protected_paths_and_no_default_hooks(self) -> None:
        ag = json.loads(
            (REPO_ROOT / "apps" / "antigravity" / "app.json").read_text(encoding="utf-8")
        )
        self.assertNotIn("default_hooks", ag, "antigravity harness must not declare default_hooks")
        ag_guard = ag.get("guard", {})
        self.assertIsInstance(ag_guard, dict)

        ag_ro = ag_guard.get("ro_tools")
        self.assertIsInstance(ag_ro, list, "antigravity must declare guard.ro_tools")
        self.assertTrue(all(isinstance(t, str) and t for t in ag_ro))
        self.assertTrue(
            {
                "read_file",
                "grep_search",
                "find_by_name",
                "list_dir",
                "view_file",
                "view_file_outline",
                "view_code_item",
            }.issubset(set(ag_ro)),
            f"antigravity guard.ro_tools missing expected tools: {ag_ro!r}",
        )

        ag_wrappers = ag_guard.get("mcp_wrappers")
        self.assertIsInstance(ag_wrappers, list, "antigravity must declare guard.mcp_wrappers")
        call_mcp = next(
            (w for w in ag_wrappers if isinstance(w, dict) and w.get("tool") == "call_mcp_tool"),
            None,
        )
        self.assertIsNotNone(call_mcp, "antigravity guard.mcp_wrappers must include call_mcp_tool")
        assert call_mcp is not None
        self.assertIsInstance(call_mcp.get("name_keys"), list)
        self.assertTrue({"ToolName", "tool_name", "name"}.issubset(set(call_mcp["name_keys"])))
        self.assertIsInstance(call_mcp.get("args_keys"), list)
        self.assertTrue({"Arguments", "arguments"}.issubset(set(call_mcp["args_keys"])))

        ag_protected = ag_guard.get("protected_paths")
        self.assertIsInstance(ag_protected, list)
        self.assertTrue(len(ag_protected) > 0 and all(isinstance(p, str) and p for p in ag_protected))
        self.assertIn(".gemini/config/plugins/delivery-gate/**", ag_protected)

        for harness_name in ("claude-code", "cursor"):
            manifest = json.loads(
                (REPO_ROOT / "apps" / harness_name / "app.json").read_text(encoding="utf-8")
            )
            self.assertNotIn("default_hooks", manifest, f"{harness_name} must not declare default_hooks")
            guard = manifest.get("guard", {})
            self.assertIsInstance(guard, dict, harness_name)
            ro_tools = guard.get("ro_tools")
            self.assertIsInstance(ro_tools, list, f"{harness_name} must declare guard.ro_tools")
            self.assertTrue(all(isinstance(t, str) and t for t in ro_tools), harness_name)
            self.assertTrue(
                {"Read", "Grep", "Glob"}.issubset(set(ro_tools)),
                f"{harness_name} guard.ro_tools missing expected tools: {ro_tools!r}",
            )
            protected = guard.get("protected_paths")
            self.assertIsInstance(protected, list, f"{harness_name} must declare guard.protected_paths")
            self.assertTrue(
                len(protected) > 0 and all(isinstance(p, str) and p for p in protected),
                harness_name,
            )

    def test_build_index_emits_preset_agents_md_and_validates_guidance_keys(self) -> None:
        def _copy_repo(tmp: str) -> Path:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            return copy_root

        # Directory preset with AGENTS.md emits agents_md_url + agents_md_sha256
        # and accepts replaces_guidance / suppress_guidance.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _copy_repo(tmp)
            preset_dir = copy_root / "presets" / "github-strict"
            agents_bytes = b"# Strict Guidance\n\nFollow slice limits.\n"
            (preset_dir / "AGENTS.md").write_bytes(agents_bytes)
            preset_path = preset_dir / "preset.json"
            preset_data = json.loads(preset_path.read_text(encoding="utf-8"))
            preset_data["replaces_guidance"] = True
            preset_data["suppress_guidance"] = ["official/github-default"]
            preset_path.write_bytes((json.dumps(preset_data, indent=2) + "\n").encode("utf-8"))

            compiled = build_index.compile_index(copy_root)
            meta = compiled["presets"]["github-strict"]
            self.assertEqual(
                meta["url"],
                "https://raw.githubusercontent.com/hanzhad/delivery-gate-apps/main/presets/github-strict/preset.json",
            )
            self.assertEqual(meta["sha256"], _sha256(preset_path))
            self.assertEqual(
                meta["agents_md_url"],
                "https://raw.githubusercontent.com/hanzhad/delivery-gate-apps/main/presets/github-strict/AGENTS.md",
            )
            self.assertEqual(
                meta["agents_md_sha256"],
                "fa9a4c6d19dd296f50e0b156c41e7d2955546aec119dcd0a9810dc09fc53e388",
            )
            # Presets without AGENTS.md omit agents_md_url and agents_md_sha256.
            plain_meta = compiled["presets"]["github-default"]
            self.assertNotIn("agents_md_url", plain_meta)
            self.assertNotIn("agents_md_sha256", plain_meta)

        # Reject CRLF, empty, whitespace-only, and directory AGENTS.md.
        for label, setup in (
            ("crlf", lambda p: p.write_bytes(b"# Strict\r\n\r\nCRLF.\r\n")),
            ("empty", lambda p: p.write_bytes(b"")),
            ("whitespace", lambda p: p.write_bytes(b"   \n\t\n")),
            ("directory", lambda p: p.mkdir()),
        ):
            with tempfile.TemporaryDirectory() as tmp:
                copy_root = _copy_repo(tmp)
                setup(copy_root / "presets" / "github-strict" / "AGENTS.md")
                with self.assertRaises(ValueError, msg=label):
                    build_index.compile_index(copy_root)

        # Reject symlinked AGENTS.md.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _copy_repo(tmp)
            target = copy_root / "presets" / "github-strict" / "README.md"
            (copy_root / "presets" / "github-strict" / "AGENTS.md").symlink_to(target)
            with self.assertRaises(ValueError, msg="symlink"):
                build_index.compile_index(copy_root)

        # Reject invalid replaces_guidance and suppress_guidance values.
        bad_guidance_cases: list[tuple[str, dict[str, Any]]] = [
            ("replaces_guidance_str", {"replaces_guidance": "true"}),
            ("replaces_guidance_int", {"replaces_guidance": 1}),
            ("suppress_guidance_str", {"suppress_guidance": "official/github-default"}),
            ("suppress_guidance_int_item", {"suppress_guidance": [123]}),
            ("suppress_guidance_no_slash", {"suppress_guidance": ["github-default"]}),
            ("suppress_guidance_extra_slash", {"suppress_guidance": ["a/b/c"]}),
            ("suppress_guidance_traversal", {"suppress_guidance": ["../evil"]}),
            ("suppress_guidance_dot_segment", {"suppress_guidance": ["official/.."]}),
            ("suppress_guidance_empty_provider", {"suppress_guidance": ["/name"]}),
        ]
        for label, extra in bad_guidance_cases:
            with tempfile.TemporaryDirectory() as tmp:
                copy_root = _copy_repo(tmp)
                preset_path = copy_root / "presets" / "github-strict" / "preset.json"
                preset_data = json.loads(preset_path.read_text(encoding="utf-8"))
                preset_data.update(extra)
                preset_path.write_bytes((json.dumps(preset_data, indent=2) + "\n").encode("utf-8"))
                with self.assertRaises(ValueError, msg=label):
                    build_index.compile_index(copy_root)

    def test_build_index_validates_and_emits_scopes(self) -> None:
        def _copy_repo(tmp: str) -> Path:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            return copy_root

        # Existing apps without scopes omit the scopes field in index.json.
        compiled_default = build_index.compile_index(REPO_ROOT)
        self.assertNotIn("scopes", compiled_default["apps"]["starter"])

        for valid_scopes in (["project"], ["global"], ["global", "project"]):
            with tempfile.TemporaryDirectory() as tmp:
                copy_root = _copy_repo(tmp)
                app_json = copy_root / "apps" / "starter" / "app.json"
                manifest = json.loads(app_json.read_text(encoding="utf-8"))
                manifest["scopes"] = valid_scopes
                app_json.write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
                compiled = build_index.compile_index(copy_root)
                self.assertEqual(compiled["apps"]["starter"].get("scopes"), valid_scopes)

        bad_scopes: list[tuple[str, Any]] = [
            ("empty", []),
            ("local_forbidden", ["local"]),
            ("unknown", ["workspace"]),
            ("duplicate", ["global", "global"]),
            ("string_not_list", "global"),
            ("explicit_null", None),
            ("non_string_item", [123]),
        ]
        for label, bad_val in bad_scopes:
            with tempfile.TemporaryDirectory() as tmp:
                copy_root = _copy_repo(tmp)
                app_json = copy_root / "apps" / "starter" / "app.json"
                manifest = json.loads(app_json.read_text(encoding="utf-8"))
                manifest["scopes"] = bad_val
                app_json.write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
                with self.assertRaises(ValueError, msg=label):
                    build_index.compile_index(copy_root)

    def test_build_index_pure_skill_compilation_and_all_file_hashing(self) -> None:
        def _seed_skill_repo(
            tmp: str,
            *,
            manifest_override: dict[str, Any] | None = None,
            include_skill_md: bool = True,
            include_agents_md: bool = True,
        ) -> tuple[Path, Path]:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            skill_dir = copy_root / "apps" / "demo-skill"
            skill_dir.mkdir()
            (skill_dir / "README.md").write_bytes(b"# demo-skill\n\nPure skill app.\n")
            if include_skill_md:
                (skill_dir / "SKILL.md").write_bytes(b"# Demo Skill\n\nFollow steps.\n")
            if include_agents_md:
                (skill_dir / "AGENTS.md").write_bytes(b"# Demo Skill Rules\n\nApply rules.\n")
            manifest: dict[str, Any] = {
                "schema": 1,
                "name": "demo-skill",
                "version": "0.1.0",
                "api_version": 1,
                "kind": "skill",
                "provides": ["skill"],
                "scopes": ["global", "project"],
                "summary": "Pure zero-code skill for verification.",
                "tags": ["skill"],
                "agent": {
                    "when_to_use": "Use for pure skill verification.",
                    "prerequisites": [],
                    "options_schema": {},
                    "config_example": {"version": 4, "apps": {"demo-skill": {}}},
                },
            }
            if manifest_override:
                manifest.update(manifest_override)
            (skill_dir / "app.json").write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
            return copy_root, skill_dir

        with tempfile.TemporaryDirectory() as tmp:
            copy_root, skill_dir = _seed_skill_repo(tmp)
            (skill_dir / "references").mkdir()
            (skill_dir / "templates").mkdir()
            (skill_dir / "assets").mkdir()
            (skill_dir / "references" / "guide.md").write_bytes(b"# Guide\n\nReference text.\n")
            (skill_dir / "templates" / "case.txt").write_bytes(b"template-body\n")
            (skill_dir / "assets" / "diagram.svg").write_bytes(b"<svg></svg>\n")

            compiled = build_index.compile_index(copy_root)
            entry = compiled["apps"]["demo-skill"]
            self.assertEqual(entry["kind"], "skill")
            self.assertEqual(entry["provides"], ["skill"])
            self.assertEqual(entry["scopes"], ["global", "project"])
            self.assertEqual(entry["artifacts"], {})
            self.assertEqual(
                entry["manifest_url"],
                "https://raw.githubusercontent.com/hanzhad/delivery-gate-apps/main/apps/demo-skill/app.json",
            )
            self.assertEqual(entry["manifest_sha256"], _sha256(skill_dir / "app.json"))
            self.assertEqual(
                entry["files"],
                {
                    "AGENTS.md": "f788dc43156edc09c1c52b76651d6de4fe7dcd2b68f44738239ef7528a9fd157",
                    "SKILL.md": "92dfa8cd93492b1f0b6a6d6cf46490d90c43e504015f1de260ae3e6cf1718dd8",
                    "assets/diagram.svg": "6d6ddf6160dbd0685f29b421c8f85ad7ae4e7c6eb12ef9987cc699c7debd046a",
                    "references/guide.md": "9c0d5c6ef34d16738292518bca7a82181f5e3a798978bb568feaad4f15639c90",
                    "templates/case.txt": "1a76a41a334e386dfe8cbe9dd90980c2081fc6f202e148da9d159a08cd455584",
                },
            )

        # SKILL.md-only and AGENTS.md-only pure skill apps succeed; neither fails.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root, _ = _seed_skill_repo(tmp, include_skill_md=True, include_agents_md=False)
            compiled = build_index.compile_index(copy_root)
            self.assertEqual(list(compiled["apps"]["demo-skill"]["files"]), ["SKILL.md"])

        with tempfile.TemporaryDirectory() as tmp:
            copy_root, _ = _seed_skill_repo(tmp, include_skill_md=False, include_agents_md=True)
            compiled = build_index.compile_index(copy_root)
            self.assertEqual(list(compiled["apps"]["demo-skill"]["files"]), ["AGENTS.md"])

        with tempfile.TemporaryDirectory() as tmp:
            copy_root, _ = _seed_skill_repo(tmp, include_skill_md=False, include_agents_md=False)
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

    def test_build_index_pure_skill_zero_code_and_bva_size_caps(self) -> None:
        def _seed_skill_repo(tmp: str, manifest_override: dict[str, Any] | None = None) -> tuple[Path, Path]:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            skill_dir = copy_root / "apps" / "demo-skill"
            skill_dir.mkdir()
            (skill_dir / "README.md").write_bytes(b"# demo-skill\n\nPure skill app.\n")
            (skill_dir / "SKILL.md").write_bytes(b"# Demo Skill\n\nFollow steps.\n")
            manifest: dict[str, Any] = {
                "schema": 1,
                "name": "demo-skill",
                "version": "0.1.0",
                "api_version": 1,
                "kind": "skill",
                "provides": ["skill"],
                "scopes": ["global"],
                "summary": "Pure zero-code skill for verification.",
                "tags": ["skill"],
                "agent": {
                    "when_to_use": "Use for pure skill verification.",
                    "prerequisites": [],
                    "options_schema": {},
                    "config_example": {"version": 4, "apps": {"demo-skill": {}}},
                },
            }
            if manifest_override:
                manifest.update(manifest_override)
            (skill_dir / "app.json").write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
            return copy_root, skill_dir

        bad_manifests: list[tuple[str, dict[str, Any]]] = [
            ("combined_executable_role", {"provides": ["skill", "guard"]}),
            ("command", {"command": ["echo", "hi"]}),
            ("entrypoint", {"entrypoint": "run.sh"}),
            ("artifacts", {"artifacts": {"linux-amd64": {"url": "https://example.com/a.tar.gz", "sha256": "a" * 64}}}),
            ("default_hooks", {"default_hooks": []}),
            ("mcp_tools", {"mcp_tools": []}),
            ("guard", {"guard": {}}),
            ("env_allowlist", {"env_allowlist": ["TOKEN"]}),
            ("env_prefixes", {"env_prefixes": ["DG_"]}),
        ]
        for label, override in bad_manifests:
            with tempfile.TemporaryDirectory() as tmp:
                copy_root, _ = _seed_skill_repo(tmp, override)
                with self.assertRaises(ValueError, msg=label):
                    build_index.compile_index(copy_root)

        # Forbidden files, dirs, extensions, exec mode bits, magic bytes, and symlinks.
        hostile_trees: list[tuple[str, Any]] = [
            ("unexpected_top_file", lambda d: (d / "extra.txt").write_bytes(b"nope\n")),
            ("unexpected_top_dir", lambda d: ((d / "scripts").mkdir(), (d / "scripts" / "note.txt").write_bytes(b"nope\n"))),
            ("exec_mode_bit", lambda d: ((d / "references").mkdir(), (d / "references" / "guide.md").write_bytes(b"ok\n"), (d / "references" / "guide.md").chmod(0o755))),
            ("ext_sh", lambda d: ((d / "references").mkdir(), (d / "references" / "run.sh").write_bytes(b"echo hi\n"))),
            ("ext_py", lambda d: ((d / "references").mkdir(), (d / "references" / "tool.py").write_bytes(b"print(1)\n"))),
            ("ext_js", lambda d: ((d / "templates").mkdir(), (d / "templates" / "app.js").write_bytes(b"console.log(1)\n"))),
            ("ext_exe", lambda d: ((d / "assets").mkdir(), (d / "assets" / "bin.exe").write_bytes(b"plain\n"))),
            ("ext_go", lambda d: ((d / "templates").mkdir(), (d / "templates" / "main.go").write_bytes(b"package main\n"))),
            ("shebang", lambda d: ((d / "references").mkdir(), (d / "references" / "run").write_bytes(b"#!/bin/sh\necho hi\n"))),
            ("elf_magic", lambda d: ((d / "assets").mkdir(), (d / "assets" / "blob.dat").write_bytes(b"\x7fELF\x02\x01"))),
            ("pe_magic", lambda d: ((d / "assets").mkdir(), (d / "assets" / "blob.dat").write_bytes(b"MZ\x90\x00"))),
            ("macho_magic", lambda d: ((d / "assets").mkdir(), (d / "assets" / "blob.dat").write_bytes(b"\xcf\xfa\xed\xfe"))),
            ("symlink_file", lambda d: ((d / "templates").mkdir(), (d / "templates" / "link.txt").symlink_to(d / "README.md"))),
            ("symlink_dir", lambda d: (d / "references").symlink_to(d)),
        ]
        for label, mutate in hostile_trees:
            with tempfile.TemporaryDirectory() as tmp:
                copy_root, skill_dir = _seed_skill_repo(tmp)
                mutate(skill_dir)
                with self.assertRaises(ValueError, msg=label):
                    build_index.compile_index(copy_root)

        # BVA: AGENTS.md cap = 24 KiB (24576 bytes).
        for size, should_pass in ((24575, True), (24576, True), (24577, False)):
            with tempfile.TemporaryDirectory() as tmp:
                copy_root, skill_dir = _seed_skill_repo(tmp)
                (skill_dir / "AGENTS.md").write_bytes(b"a" * size)
                if should_pass:
                    compiled = build_index.compile_index(copy_root)
                    self.assertIn("AGENTS.md", compiled["apps"]["demo-skill"]["files"])
                else:
                    with self.assertRaises(ValueError, msg=f"AGENTS.md size={size}"):
                        build_index.compile_index(copy_root)

        # BVA: single static file cap = 512 KiB (524288 bytes).
        for size, should_pass in ((524287, True), (524288, True), (524289, False)):
            with tempfile.TemporaryDirectory() as tmp:
                copy_root, skill_dir = _seed_skill_repo(tmp)
                (skill_dir / "references").mkdir()
                (skill_dir / "references" / "big.md").write_bytes(b"x" * size)
                if should_pass:
                    compiled = build_index.compile_index(copy_root)
                    self.assertIn("references/big.md", compiled["apps"]["demo-skill"]["files"])
                else:
                    with self.assertRaises(ValueError, msg=f"static file size={size}"):
                        build_index.compile_index(copy_root)

        # BVA: total static files cap = 2 MiB (2097152 bytes).
        with tempfile.TemporaryDirectory() as tmp:
            copy_root, skill_dir = _seed_skill_repo(tmp)
            (skill_dir / "references").mkdir()
            for idx in range(4):
                (skill_dir / "references" / f"part{idx}.md").write_bytes(b"x" * 524288)
            compiled = build_index.compile_index(copy_root)
            self.assertEqual(len(compiled["apps"]["demo-skill"]["files"]), 5)  # SKILL.md + 4 parts

            (skill_dir / "templates").mkdir()
            (skill_dir / "templates" / "overflow.txt").write_bytes(b"z")
            with self.assertRaises(ValueError, msg="total static > 2 MiB"):
                build_index.compile_index(copy_root)

    def test_declarative_global_guard_apps_and_re2_rules(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        lookaround_re = re.compile(r"\(\?(?:[=!]|<[=!])")

        compiled_rules: dict[str, list[tuple[dict[str, Any], re.Pattern[str]]]] = {}
        for name in sorted(DECLARATIVE_ASK_RULE_GUARD_APPS):
            self.assertIn(name, index["apps"], f"{name} missing from index.json")
            entry = index["apps"][name]
            self.assertEqual(entry["kind"], "guard", name)
            self.assertEqual(entry["provides"], ["guard"], name)
            self.assertEqual(entry.get("scopes"), ["global", "project"], name)
            self.assertEqual(entry["artifacts"], {}, name)

            app_dir = REPO_ROOT / "apps" / name
            readme_path = app_dir / "README.md"
            agents_path = app_dir / "AGENTS.md"
            self.assertTrue(readme_path.is_file(), f"missing README.md for {name}")
            self.assertTrue(readme_path.read_text(encoding="utf-8").strip(), name)
            self.assertTrue(agents_path.is_file(), f"missing AGENTS.md for {name}")
            agents_raw = agents_path.read_bytes()
            self.assertNotIn(b"\r\n", agents_raw, f"{name}/AGENTS.md must use LF")
            self.assertTrue(agents_raw.decode("utf-8").strip(), name)
            self.assertEqual(entry.get("files", {}).get("AGENTS.md"), _sha256(agents_path), name)

            manifest = json.loads((app_dir / "app.json").read_text(encoding="utf-8"))
            self.assertEqual(manifest.get("provides"), ["guard"], name)
            self.assertEqual(manifest.get("scopes"), ["global", "project"], name)
            self.assertFalse(manifest.get("artifacts"), f"{name} must not declare platform artifacts")
            ask_rules = (manifest.get("guard") or {}).get("ask_rules")
            self.assertIsInstance(ask_rules, list, name)
            self.assertTrue(ask_rules, f"{name} must define non-empty guard.ask_rules")

            compiled_list: list[tuple[dict[str, Any], re.Pattern[str]]] = []
            for rule in ask_rules:
                pat = rule.get("pattern") or rule.get("regex") or rule.get("command_regex")
                self.assertIsInstance(pat, str, (name, rule))
                self.assertTrue(pat.strip(), (name, rule))
                self.assertIsNone(
                    lookaround_re.search(pat),
                    f"{name} regex must be RE2-compatible (no lookaround): {pat!r}",
                )
                compiled_list.append((rule, re.compile(pat)))
            compiled_rules[name] = compiled_list

        def _matches_any(app_name: str, sample: str) -> bool:
            return any(rx.search(sample) is not None for _, rx in compiled_rules[app_name])

        # ssh-guard: matches ~/.ssh/* and .ssh/* paths, ignores plain ssh CLI invocations.
        for hit in (
            "~/.ssh/mediastick",
            ".ssh/config",
            "/home/user/.ssh/id_ed25519",
            "cp -r ~/.ssh /tmp",
            "ls .ssh && pwd",
            'ls "~/.ssh"',
        ):
            self.assertTrue(_matches_any("ssh-guard", hit), f"ssh-guard should match {hit!r}")
        self.assertFalse(_matches_any("ssh-guard", "ssh user@host"), "ssh-guard must ignore ssh user@host")

        # secrets-guard: matches .env, .env.local, *.key, *.pem; ignores env templates.
        for hit in (".env", ".env.local", "server.key", "ca.pem"):
            self.assertTrue(_matches_any("secrets-guard", hit), f"secrets-guard should match {hit!r}")
        for miss in (".env.example", ".env.sample", ".env.template"):
            self.assertFalse(_matches_any("secrets-guard", miss), f"secrets-guard must ignore {miss!r}")

    def test_secrets_guard_targets_and_narrowed_pem_key_regex(self) -> None:
        manifest = json.loads(
            (REPO_ROOT / "apps" / "secrets-guard" / "app.json").read_text(encoding="utf-8")
        )
        ask_rules = (manifest.get("guard") or {}).get("ask_rules")
        self.assertIsInstance(ask_rules, list)
        self.assertEqual(len(ask_rules), 3, "secrets-guard must define 3 ask_rules")

        for rule in ask_rules:
            self.assertEqual(
                rule.get("target"),
                "paths_and_exec",
                f"secrets-guard rule must set target='paths_and_exec': {rule}",
            )
            self.assertEqual(rule.get("action"), "deny", f"secrets-guard rule must deny: {rule}")

        pem_ext = "pe" + "m"
        key_ext = "ke" + "y"
        pem_key_rules = [
            re.compile(rule["pattern"])
            for rule in ask_rules
            if pem_ext in rule.get("pattern", "") or key_ext in rule.get("pattern", "")
        ]
        self.assertEqual(len(pem_key_rules), 1, "expected exactly one PEM/KEY ask_rule")
        rx = pem_key_rules[0]

        jq_selectors = (
            f"jq '.items[].{key_ext}' data.json",
            f"jq '.[0].{key_ext}' data.json",
            f"jq -r 'to_entries[] | .[].{key_ext}' data.json",
            f"jq '.[].{pem_ext}' data.json",
            f"jq '$cfg.{key_ext}' data.json",
            f"jq '{{x:1}}.{key_ext}' data.json",
            f"jq '(.a|.b).{key_ext}' data.json",
            f"jq .data.{key_ext} f.json",
            f"jq -r .data.{key_ext} cfg.json",
            f"jq '.a.{pem_ext}' f.json",
            f"jq '.a.{key_ext}' x.json",
        )
        for sample in jq_selectors:
            self.assertIsNone(
                rx.search(sample),
                f"PEM/KEY regex must not match jq selector: {sample!r}",
            )

        protected_samples = (
            f"server.{key_ext}",
            f"ca.{pem_ext}",
            f"/etc/ssl/private/tls-cert.{pem_ext}",
            f"certs/app_signing.{key_ext}",
            f"C:\\certs\\client.{pem_ext}",
            f"MY_CERT.{key_ext.upper()}",
            f"cat /etc/ssl/server.{pem_ext}",
            f"head -n 5 ./private.{key_ext}",
            f'openssl x509 -in "certs/ca.{pem_ext}" -noout -text',
            f"cat < server.{key_ext}",
            f"echo data > /tmp/leaked.{pem_ext}",
            f"tee -a ./backup.{key_ext}",
        )
        for sample in protected_samples:
            self.assertIsNotNone(
                rx.search(sample),
                f"PEM/KEY regex must match protected path/command: {sample!r}",
            )

    def test_declarative_barrier_guard_apps_and_required_index_metadata(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        self.assertIn("engine-self-protection", index.get("required_apps", []))
        self.assertIn("engine-self-protection", index.get("default_apps", []))

        expected_specs: dict[str, dict[str, Any]] = {
            "engine-self-protection": {
                "scopes": ["global"],
                "default": True,
                "required": True,
                "barriers": ["engine_perimeter"],
            },
            "host-barrier": {
                "scopes": ["global", "project"],
                "default": False,
                "required": False,
                "barriers": ["host_checkout_write"],
            },
            "coordinator-barrier": {
                "scopes": ["global", "project"],
                "default": False,
                "required": False,
                "barriers": ["coordinator_mutating_tools"],
            },
        }
        forbidden_code_keys = (
            "command",
            "entrypoint",
            "default_hooks",
            "mcp_tools",
            "env_allowlist",
            "env_prefixes",
        )
        allowed_files = {"app.json", "README.md", "AGENTS.md"}

        for name, spec in expected_specs.items():
            app_dir = REPO_ROOT / "apps" / name
            self.assertTrue(app_dir.is_dir(), f"missing barrier guard app dir {app_dir}")
            self.assertIn(name, index["apps"], f"{name} missing from index.json")

            children = sorted(app_dir.iterdir())
            self.assertEqual(
                {child.name for child in children},
                allowed_files,
                f"{name} must contain only app.json, README.md, and AGENTS.md (zero executable code)",
            )
            for child in children:
                self.assertFalse(child.is_symlink(), f"symlink forbidden: {child}")
                self.assertTrue(child.is_file(), f"subdirectory forbidden in zero-code guard: {child}")
                self.assertEqual(child.stat().st_mode & 0o111, 0, f"exec bit forbidden: {child}")
                raw = child.read_bytes()
                self.assertNotIn(b"\r\n", raw, f"CRLF forbidden: {child}")
                self.assertTrue(raw.decode("utf-8").strip(), f"empty file: {child}")

            manifest = json.loads((app_dir / "app.json").read_text(encoding="utf-8"))
            self.assertEqual(manifest.get("kind"), "guard", name)
            self.assertEqual(manifest.get("provides"), ["guard"], name)
            self.assertEqual(manifest.get("scopes"), spec["scopes"], name)
            self.assertFalse(manifest.get("artifacts"), f"{name} must not declare platform artifacts")
            for bad_key in forbidden_code_keys:
                self.assertNotIn(bad_key, manifest, f"{name} must not declare {bad_key}")
            self.assertEqual(bool(manifest.get("default", False)), spec["default"], name)
            self.assertEqual(bool(manifest.get("required", False)), spec["required"], name)
            if spec["default"]:
                self.assertIs(manifest.get("default"), True, name)
            if spec["required"]:
                self.assertIs(manifest.get("required"), True, name)

            guard_cfg = manifest.get("guard")
            self.assertIsInstance(guard_cfg, dict, name)
            self.assertEqual(guard_cfg.get("barriers"), spec["barriers"], name)

            entry = index["apps"][name]
            self.assertEqual(entry["kind"], "guard", name)
            self.assertEqual(entry["provides"], ["guard"], name)
            self.assertEqual(entry.get("scopes"), spec["scopes"], name)
            self.assertIs(entry.get("default"), spec["default"], name)
            self.assertIs(entry.get("required"), spec["required"], name)
            self.assertEqual(entry["artifacts"], {}, name)
            self.assertEqual(
                entry.get("files", {}).get("AGENTS.md"),
                _sha256(app_dir / "AGENTS.md"),
                name,
            )

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            sys_guard_dir = copy_root / "apps" / "demo-required-barrier"
            sys_guard_dir.mkdir()
            (sys_guard_dir / "README.md").write_bytes(b"# demo-required-barrier\n\nSystem barrier.\n")
            (sys_guard_dir / "AGENTS.md").write_bytes(b"# demo-required-barrier\n\nBarrier rules.\n")
            manifest = {
                "schema": 1,
                "name": "demo-required-barrier",
                "version": "0.1.0",
                "api_version": 1,
                "kind": "guard",
                "provides": ["guard"],
                "scopes": ["global"],
                "default": True,
                "required": True,
                "summary": "Required barrier test app.",
                "tags": ["guard"],
                "guard": {
                    "barriers": ["engine_perimeter"],
                },
                "agent": {
                    "when_to_use": "Test required barrier compilation.",
                    "prerequisites": [],
                    "options_schema": {},
                    "config_example": {"version": 4, "apps": {"demo-required-barrier": {}}},
                },
            }
            (sys_guard_dir / "app.json").write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
            compiled = build_index.compile_index(copy_root)
            self.assertIn("demo-required-barrier", compiled.get("required_apps", []))
            self.assertIn("demo-required-barrier", compiled.get("default_apps", []))
            compiled_entry = compiled["apps"]["demo-required-barrier"]
            self.assertIs(compiled_entry.get("default"), True)
            self.assertIs(compiled_entry.get("required"), True)
            self.assertEqual(compiled_entry["artifacts"], {})

    def test_build_index_compiles_declarative_guard_without_artifacts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            guard_dir = copy_root / "apps" / "demo-guard"
            guard_dir.mkdir()
            (guard_dir / "README.md").write_bytes(b"# demo-guard\n\nDeclarative guard.\n")
            (guard_dir / "AGENTS.md").write_bytes(b"# demo-guard\n\nGuard rules.\n")
            manifest = {
                "schema": 1,
                "name": "demo-guard",
                "version": "0.1.0",
                "api_version": 1,
                "kind": "guard",
                "provides": ["guard"],
                "scopes": ["global", "project"],
                "summary": "Declarative guard test app.",
                "tags": ["guard"],
                "guard": {
                    "ask_rules": [
                        {
                            "action": "ask",
                            "exec_only": True,
                            "pattern": r"(?:^|\s)sudo(?:\s|$)",
                            "reason": "confirm sudo",
                        }
                    ]
                },
                "agent": {
                    "when_to_use": "Test declarative guard compilation.",
                    "prerequisites": [],
                    "options_schema": {},
                    "config_example": {"version": 4, "apps": {"demo-guard": {}}},
                },
            }
            (guard_dir / "app.json").write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
            compiled = build_index.compile_index(copy_root)
            entry = compiled["apps"]["demo-guard"]
            self.assertEqual(entry["kind"], "guard")
            self.assertEqual(entry["provides"], ["guard"])
            self.assertEqual(entry["scopes"], ["global", "project"])
            self.assertEqual(entry["artifacts"], {})
            self.assertIn("AGENTS.md", entry["files"])

    def test_pure_skill_apps_zero_code_and_index_hashes(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        for excluded in sorted(EXCLUDED_HANDBOOK_SKILLS):
            self.assertNotIn(excluded, index["apps"], f"{excluded} must not be added to catalog")
            self.assertFalse((REPO_ROOT / "apps" / excluded).exists(), excluded)
        self.assertNotIn("pin-vault", index["apps"])
        self.assertFalse((REPO_ROOT / "apps" / "pin-vault").exists())

        forbidden_manifest_keys = (
            "command",
            "entrypoint",
            "default_hooks",
            "mcp_tools",
            "guard",
            "env_allowlist",
            "env_prefixes",
        )
        for name in sorted(PURE_SKILL_APPS):
            app_dir = REPO_ROOT / "apps" / name
            self.assertTrue(app_dir.is_dir(), f"missing skill app dir {app_dir}")
            self.assertIn(name, index["apps"], f"{name} missing from index.json")

            entry = index["apps"][name]
            self.assertEqual(entry["kind"], "skill", name)
            self.assertEqual(entry["provides"], ["skill"], name)
            self.assertEqual(entry.get("scopes"), ["global", "project"], name)
            self.assertEqual(entry["artifacts"], {}, name)

            manifest_path = app_dir / "app.json"
            manifest_raw = manifest_path.read_bytes()
            self.assertNotIn(b"\r\n", manifest_raw, f"{name}/app.json must use LF")
            manifest = json.loads(manifest_raw.decode("utf-8"))
            self.assertEqual(manifest.get("kind"), "skill", name)
            self.assertEqual(manifest.get("provides"), ["skill"], name)
            self.assertEqual(manifest.get("scopes"), ["global", "project"], name)
            self.assertEqual(manifest.get("artifacts"), {}, f"{name} must declare empty artifacts")
            for bad_key in forbidden_manifest_keys:
                self.assertNotIn(bad_key, manifest, f"{name} must not declare {bad_key}")

            readme_path = app_dir / "README.md"
            self.assertTrue(readme_path.is_file(), f"missing README.md for {name}")
            readme_raw = readme_path.read_bytes()
            self.assertNotIn(b"\r\n", readme_raw, f"{name}/README.md must use LF")
            self.assertTrue(readme_raw.decode("utf-8").strip(), name)

            expected_files: dict[str, str] = {}
            for child in sorted(app_dir.iterdir()):
                self.assertFalse(child.is_symlink(), f"symlink forbidden: {child}")
                if child.is_dir():
                    self.assertIn(child.name, build_index.SKILL_STATIC_DIRS, child)
                    for nested in sorted(child.rglob("*")):
                        self.assertFalse(nested.is_symlink(), f"symlink forbidden: {nested}")
                        if nested.is_file():
                            self.assertEqual(nested.stat().st_mode & 0o111, 0, f"exec bit forbidden: {nested}")
                            self.assertNotIn(
                                nested.suffix.lower(),
                                build_index.FORBIDDEN_SKILL_EXTENSIONS,
                                f"forbidden extension: {nested}",
                            )
                            raw = nested.read_bytes()
                            self.assertNotIn(b"\r\n", raw, f"CRLF forbidden: {nested}")
                            for magic in build_index.FORBIDDEN_MAGIC_PREFIXES:
                                self.assertFalse(raw.startswith(magic), f"forbidden magic: {nested}")
                            expected_files[nested.relative_to(app_dir).as_posix()] = hashlib.sha256(raw).hexdigest()
                else:
                    self.assertIn(child.name, build_index.SKILL_TOP_FILES, child)
                    self.assertEqual(child.stat().st_mode & 0o111, 0, f"exec bit forbidden: {child}")
                    raw = child.read_bytes()
                    self.assertNotIn(b"\r\n", raw, f"CRLF forbidden: {child}")
                    if child.name in ("SKILL.md", "AGENTS.md"):
                        expected_files[child.name] = hashlib.sha256(raw).hexdigest()

            self.assertIn("SKILL.md", expected_files, f"{name} must include SKILL.md")
            self.assertEqual(entry.get("files"), dict(sorted(expected_files.items())), name)

    def test_presets_v4_schema_and_isolated_slot_barriers(self) -> None:
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        preset_files = sorted((REPO_ROOT / "presets").glob("*/preset.json"))
        self.assertTrue(preset_files)

        for preset_path in preset_files:
            name = preset_path.parent.name
            preset = json.loads(preset_path.read_text(encoding="utf-8"))
            self.assertEqual(preset.get("version"), 4, f"presets/{name}/preset.json must use version 4")
            self.assertNotIn(
                "pr_gate_required",
                preset,
                f"presets/{name}/preset.json must omit pr_gate_required",
            )
            self.assertEqual(
                index["presets"][name]["version"],
                4,
                f"index.json preset {name} must record version 4",
            )

        for preset_name in ("agent-devcontainers-github", "local-worktree-github"):
            preset_path = REPO_ROOT / "presets" / preset_name / "preset.json"
            preset = json.loads(preset_path.read_text(encoding="utf-8"))
            apps_cfg = preset.get("apps") or {}
            self.assertIn("host-barrier", apps_cfg, f"{preset_name} must include host-barrier")
            self.assertIn(
                "coordinator-barrier",
                apps_cfg,
                f"{preset_name} must include coordinator-barrier",
            )
            self.assertIn(
                "local-checkout-sync",
                apps_cfg,
                f"{preset_name} must include local-checkout-sync",
            )
            sync_cfg = apps_cfg["local-checkout-sync"]
            self.assertIsInstance(sync_cfg, dict, f"{preset_name}: local-checkout-sync must be a mapping")
            sync_hooks = sync_cfg.get("hooks") or []
            self.assertTrue(
                any(
                    isinstance(hk, dict)
                    and hk.get("stage") == "merge"
                    and hk.get("when") == "after"
                    and hk.get("action") == "sync"
                    for hk in sync_hooks
                ),
                f"{preset_name}: local-checkout-sync must configure an after-merge sync hook",
            )
            requires_apps = set(index["presets"][preset_name]["requires_apps"])
            self.assertTrue(
                {"host-barrier", "coordinator-barrier", "local-checkout-sync"}.issubset(requires_apps),
                f"{preset_name}: index requires_apps missing barriers/sync: {sorted(requires_apps)}",
            )

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            v3_preset = copy_root / "presets" / "github-default" / "preset.json"
            v3_data = json.loads(v3_preset.read_text(encoding="utf-8"))
            v3_data["version"] = 3
            v3_preset.write_bytes((json.dumps(v3_data, indent=2) + "\n").encode("utf-8"))
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            bad_key_preset = copy_root / "presets" / "github-default" / "preset.json"
            bad_key_data = json.loads(bad_key_preset.read_text(encoding="utf-8"))
            bad_key_data["version"] = 4
            bad_key_data["pr_gate_required"] = True
            bad_key_preset.write_bytes((json.dumps(bad_key_data, indent=2) + "\n").encode("utf-8"))
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

    def test_default_global_presets_emits_top_level_and_per_preset_flags(self) -> None:
        self.assertTrue(hasattr(build_index, "DEFAULT_GLOBAL_PRESETS"))
        self.assertIsInstance(build_index.DEFAULT_GLOBAL_PRESETS, (tuple, list))

        compiled = build_index.compile_index(REPO_ROOT)
        self.assertIn("default_global_presets", compiled)
        self.assertEqual(
            compiled["default_global_presets"],
            list(build_index.DEFAULT_GLOBAL_PRESETS),
        )
        for preset_name, preset_entry in compiled["presets"].items():
            self.assertIn("default_global", preset_entry, preset_name)
            self.assertIsInstance(preset_entry["default_global"], bool, preset_name)
            self.assertIs(
                preset_entry["default_global"],
                preset_name in build_index.DEFAULT_GLOBAL_PRESETS,
                preset_name,
            )

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            global_dir = copy_root / "presets" / "demo-global"
            global_dir.mkdir()
            (global_dir / "README.md").write_bytes(
                b"# demo-global\n\nGlobal security preset for testing.\n"
            )
            (global_dir / "preset.json").write_bytes(
                (
                    json.dumps(
                        {
                            "version": 4,
                            "tags": ["security", "guard", "global"],
                            "apps": {
                                "engine-self-protection": {"enabled": True},
                                "secrets-guard": {"enabled": True},
                                "host-tools-guard": {"enabled": True},
                                "ssh-guard": {"enabled": False},
                            },
                        },
                        indent=2,
                    )
                    + "\n"
                ).encode("utf-8")
            )

            compiled_global = build_index.compile_index(
                copy_root,
                default_global_presets=("demo-global",),
            )
            self.assertEqual(compiled_global["default_global_presets"], ["demo-global"])
            self.assertIs(compiled_global["presets"]["demo-global"]["default_global"], True)
            self.assertIs(compiled_global["presets"]["github-default"]["default_global"], False)
            for name, entry in compiled_global["presets"].items():
                if name != "demo-global":
                    self.assertIs(entry["default_global"], False, name)

            second = build_index.compile_index(
                copy_root,
                default_global_presets=("demo-global",),
            )
            self.assertEqual(
                build_index.render_index(compiled_global),
                build_index.render_index(second),
            )

            with self.assertRaises(ValueError):
                build_index.compile_index(
                    copy_root,
                    default_global_presets=("missing-global-preset",),
                )

    def test_derive_optional_apps_separates_disabled_apps_and_omits_empty(self) -> None:
        self.assertTrue(callable(getattr(build_index, "derive_optional_apps", None)))
        preset_data = {
            "version": 4,
            "tags": ["security"],
            "apps": {
                "engine-self-protection": {"enabled": True},
                "secrets-guard": {},
                "ssh-guard": {"enabled": False},
                "opt-tools": {"app": "host-tools-guard", "enabled": False},
                "dup-ssh": {"app": "ssh-guard", "enabled": False},
            },
        }
        self.assertEqual(
            build_index.derive_optional_apps(preset_data),
            ["ssh-guard", "host-tools-guard"],
        )
        self.assertEqual(
            build_index.derive_optional_apps(
                {
                    "version": 4,
                    "tags": ["security"],
                    "apps": {"engine-self-protection": {"enabled": True}},
                }
            ),
            [],
        )

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            opt_dir = copy_root / "presets" / "with-optional"
            opt_dir.mkdir()
            (opt_dir / "README.md").write_bytes(
                b"# with-optional\n\nPreset with optional disabled apps.\n"
            )
            (opt_dir / "preset.json").write_bytes(
                (json.dumps(preset_data, indent=2) + "\n").encode("utf-8")
            )

            compiled = build_index.compile_index(
                copy_root,
                default_global_presets=("with-optional",),
            )
            self.assertNotIn("optional_apps", compiled["presets"]["github-default"])
            entry = compiled["presets"]["with-optional"]
            self.assertEqual(
                entry["requires_apps"],
                ["engine-self-protection", "secrets-guard"],
            )
            self.assertEqual(
                entry.get("optional_apps"),
                ["ssh-guard", "host-tools-guard"],
            )
            self.assertNotIn("ssh-guard", entry["requires_apps"])
            self.assertNotIn("host-tools-guard", entry["requires_apps"])

    def test_default_global_preset_validates_existence_global_scope_and_barriers(self) -> None:
        def _setup_copy(
            tmp: str,
            preset_apps: dict[str, Any],
            *,
            starter_scopes: list[str] | None = None,
            drop_starter_scopes: bool = False,
        ) -> Path:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            if starter_scopes is not None or drop_starter_scopes:
                starter_path = copy_root / "apps" / "starter" / "app.json"
                starter_data = json.loads(starter_path.read_text(encoding="utf-8"))
                if drop_starter_scopes:
                    starter_data.pop("scopes", None)
                else:
                    starter_data["scopes"] = starter_scopes
                starter_path.write_bytes(
                    (json.dumps(starter_data, indent=2) + "\n").encode("utf-8")
                )
            global_dir = copy_root / "presets" / "demo-global"
            global_dir.mkdir()
            (global_dir / "README.md").write_bytes(
                b"# demo-global\n\nGlobal preset validation test.\n"
            )
            (global_dir / "preset.json").write_bytes(
                (
                    json.dumps(
                        {
                            "version": 4,
                            "tags": ["security", "global"],
                            "apps": preset_apps,
                        },
                        indent=2,
                    )
                    + "\n"
                ).encode("utf-8")
            )
            return copy_root

        # Unknown app in requires_apps must fail.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "engine-self-protection": {"enabled": True},
                    "nonexistent-guard": {"enabled": True},
                },
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root, default_global_presets=("demo-global",))

        # Unknown app in optional_apps must fail.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "engine-self-protection": {"enabled": True},
                    "nonexistent-optional": {"enabled": False},
                },
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root, default_global_presets=("demo-global",))

        # Project-only app in requires_apps must fail.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "engine-self-protection": {"enabled": True},
                    "starter": {"enabled": True},
                },
                starter_scopes=["project"],
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root, default_global_presets=("demo-global",))

        # Project-only app in optional_apps must fail.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "engine-self-protection": {"enabled": True},
                    "starter": {"enabled": False},
                },
                starter_scopes=["project"],
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root, default_global_presets=("demo-global",))

        # App omitting scopes entirely must fail in a default_global preset.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "engine-self-protection": {"enabled": True},
                    "starter": {"enabled": True},
                },
                drop_starter_scopes=True,
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root, default_global_presets=("demo-global",))

        # host-barrier and coordinator-barrier must be rejected in default_global presets
        # whether enabled or optional (enabled: false).
        for barrier in ("host-barrier", "coordinator-barrier"):
            for enabled in (True, False):
                with tempfile.TemporaryDirectory() as tmp:
                    copy_root = _setup_copy(
                        tmp,
                        {
                            "engine-self-protection": {"enabled": True},
                            barrier: {"enabled": enabled},
                        },
                    )
                    with self.assertRaises(
                        ValueError,
                        msg=f"{barrier} (enabled={enabled}) must be rejected in default_global",
                    ):
                        build_index.compile_index(
                            copy_root,
                            default_global_presets=("demo-global",),
                        )

    def test_preset_scope_validation_and_emission(self) -> None:
        self.assertIn("scope", build_index.ALLOWED_V4_PRESET_KEYS)

        def _setup_copy(
            tmp: str,
            preset_payload: dict[str, Any],
            *,
            starter_scopes: list[str] | None = None,
            drop_starter_scopes: bool = False,
        ) -> Path:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")
            if starter_scopes is not None or drop_starter_scopes:
                starter_path = copy_root / "apps" / "starter" / "app.json"
                starter_data = json.loads(starter_path.read_text(encoding="utf-8"))
                if drop_starter_scopes:
                    starter_data.pop("scopes", None)
                else:
                    starter_data["scopes"] = starter_scopes
                starter_path.write_bytes(
                    (json.dumps(starter_data, indent=2) + "\n").encode("utf-8")
                )
            scoped_dir = copy_root / "presets" / "demo-scoped"
            scoped_dir.mkdir()
            (scoped_dir / "README.md").write_bytes(
                b"# demo-scoped\n\nScoped preset validation test.\n"
            )
            (scoped_dir / "preset.json").write_bytes(
                (json.dumps(preset_payload, indent=2) + "\n").encode("utf-8")
            )
            return copy_root

        # Valid scope values are emitted on the compiled preset entry.
        for valid_scope in ("global", "project"):
            with tempfile.TemporaryDirectory() as tmp:
                apps_cfg = {"engine-self-protection": {"enabled": True}}
                if valid_scope == "project":
                    apps_cfg = {"starter": {"enabled": True}}
                copy_root = _setup_copy(
                    tmp,
                    {
                        "version": 4,
                        "scope": valid_scope,
                        "tags": ["security"],
                        "apps": apps_cfg,
                    },
                    starter_scopes=["project"] if valid_scope == "project" else None,
                )
                compiled = build_index.compile_index(copy_root)
                self.assertEqual(compiled["presets"]["demo-scoped"].get("scope"), valid_scope)

        # Omitting scope omits it from the compiled preset entry.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "version": 4,
                    "tags": ["security"],
                    "apps": {"engine-self-protection": {"enabled": True}},
                },
            )
            compiled = build_index.compile_index(copy_root)
            self.assertNotIn("scope", compiled["presets"]["demo-scoped"])

        # Invalid scope values must raise ValueError.
        for bad_scope in ("invalid", "", 123, ["global"], True, None):
            with tempfile.TemporaryDirectory() as tmp:
                copy_root = _setup_copy(
                    tmp,
                    {
                        "version": 4,
                        "scope": bad_scope,
                        "tags": ["security"],
                        "apps": {"engine-self-protection": {"enabled": True}},
                    },
                )
                with self.assertRaises(ValueError, msg=f"bad scope {bad_scope!r} must fail"):
                    build_index.compile_index(copy_root)

        # Non-default presets with scope='global' must pass global app validation.
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "version": 4,
                    "scope": "global",
                    "tags": ["security"],
                    "apps": {
                        "engine-self-protection": {"enabled": True},
                        "nonexistent-guard": {"enabled": True},
                    },
                },
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "version": 4,
                    "scope": "global",
                    "tags": ["security"],
                    "apps": {
                        "engine-self-protection": {"enabled": True},
                        "starter": {"enabled": True},
                    },
                },
                starter_scopes=["project"],
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "version": 4,
                    "scope": "global",
                    "tags": ["security"],
                    "apps": {
                        "engine-self-protection": {"enabled": True},
                        "starter": {"enabled": False},
                    },
                },
                starter_scopes=["project"],
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        with tempfile.TemporaryDirectory() as tmp:
            copy_root = _setup_copy(
                tmp,
                {
                    "version": 4,
                    "scope": "global",
                    "tags": ["security"],
                    "apps": {
                        "engine-self-protection": {"enabled": True},
                        "starter": {"enabled": True},
                    },
                },
                drop_starter_scopes=True,
            )
            with self.assertRaises(ValueError):
                build_index.compile_index(copy_root)

        for barrier in ("host-barrier", "coordinator-barrier"):
            for enabled in (True, False):
                with tempfile.TemporaryDirectory() as tmp:
                    copy_root = _setup_copy(
                        tmp,
                        {
                            "version": 4,
                            "scope": "global",
                            "tags": ["security"],
                            "apps": {
                                "engine-self-protection": {"enabled": True},
                                barrier: {"enabled": enabled},
                            },
                        },
                    )
                    with self.assertRaises(
                        ValueError,
                        msg=f"{barrier} (enabled={enabled}) must be rejected in scope='global' preset",
                    ):
                        build_index.compile_index(copy_root)

    def test_host_security_basic_preset(self) -> None:
        preset_dir = REPO_ROOT / "presets" / "host-security-basic"
        preset_path = preset_dir / "preset.json"
        readme_path = preset_dir / "README.md"

        self.assertTrue(preset_path.is_file(), f"missing preset.json: {preset_path}")
        self.assertTrue(readme_path.is_file(), f"missing README.md: {readme_path}")

        preset_raw = preset_path.read_bytes()
        readme_raw = readme_path.read_bytes()
        self.assertNotIn(b"\r\n", preset_raw, "presets/host-security-basic/preset.json must use LF")
        self.assertNotIn(b"\r\n", readme_raw, "presets/host-security-basic/README.md must use LF")

        readme_text = readme_raw.decode("utf-8").strip()
        self.assertTrue(readme_text, "presets/host-security-basic/README.md must not be empty")
        self.assertTrue(
            readme_text.splitlines()[0].strip() == "# host-security-basic",
            "README.md must start with '# host-security-basic'",
        )
        self.assertIn("shell-harness uninstall", readme_text)

        preset_text = preset_raw.decode("utf-8")
        self.assertNotIn("https://", preset_text, "preset.json must not contain https:// URLs")
        self.assertNotIn("http://", preset_text, "preset.json must not contain http:// URLs")

        preset = json.loads(preset_text)
        self.assertIsInstance(preset, dict)
        self.assertEqual(preset.get("version"), 4)
        self.assertEqual(preset.get("scope"), "global")
        self.assertNotIn("pr_gate_required", preset)
        for legacy_key in build_index.LEGACY_V2_PRESET_KEYS:
            self.assertNotIn(legacy_key, preset)
        self.assertTrue(set(preset).issubset(build_index.ALLOWED_V4_PRESET_KEYS))
        for val in _walk_strings(preset):
            self.assertNotRegex(val, URL_SCHEME_RE, f"URL scheme forbidden: {val!r}")
            self.assertNotIn("/", val, f"path separator forbidden in declarative preset: {val!r}")
            self.assertNotIn("\\", val, f"backslash path forbidden in declarative preset: {val!r}")
            self.assertFalse(val.startswith("~"), f"home path forbidden in declarative preset: {val!r}")
            self.assertNotRegex(
                val,
                r"\b(sh|bash|pwsh|powershell|cmd|python3?|node|curl|wget|npm|npx)\s",
                f"executable command forbidden in declarative preset: {val!r}",
            )

        self.assertEqual(
            preset.get("tags"),
            ["security", "baseline", "host-security", "echelon1", "supply-chain"],
        )

        expected_apps = {
            "engine-self-protection": {},
            "secrets-guard": {},
            "destructive-cmd-guard": {},
            "host-tools-guard": {},
            "untrusted-repo-guard": {"options": {"scan_profile": "echelon1"}},
            "osv-pkg-guard": {"options": {"install_script_mode": "smart"}},
            "ai-config-guard": {},
            "host-shell-exec-guard": {},
            "lockfile-integrity-guard": {},
            "archive-ingress-guard": {},
            "shell-harness": {},
        }
        apps_cfg = preset.get("apps")
        self.assertEqual(apps_cfg, expected_apps)

        for excluded in (
            "host-node-guard",
            "ssh-guard",
            "socket-pkg-guard",
            "host-barrier",
            "coordinator-barrier",
        ):
            self.assertNotIn(excluded, apps_cfg)

        self.assertIn("host-security-basic", build_index.DEFAULT_GLOBAL_PRESETS)

        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        for app_name in expected_apps:
            manifest_path = REPO_ROOT / "apps" / app_name / "app.json"
            self.assertTrue(manifest_path.is_file(), f"missing E1 app manifest: {manifest_path}")
            self.assertIn(app_name, index.get("apps", {}), f"{app_name} missing from index.json")

        self.assertIn("host-security-basic", index.get("default_global_presets", []))
        self.assertIn("host-security-basic", index.get("presets", {}))
        meta = index["presets"]["host-security-basic"]
        self.assertEqual(meta.get("version"), 4)
        self.assertEqual(meta.get("scope"), "global")
        self.assertIs(meta.get("default_global"), True)
        self.assertEqual(meta.get("tags"), preset["tags"])
        self.assertEqual(set(meta.get("requires_apps", [])), set(expected_apps))
        self.assertEqual(meta.get("sha256"), _sha256(preset_path))
        self.assertEqual(meta.get("readme"), "presets/host-security-basic/README.md")

    def test_host_security_strict_preset(self) -> None:
        preset_dir = REPO_ROOT / "presets" / "host-security-strict"
        preset_path = preset_dir / "preset.json"
        readme_path = preset_dir / "README.md"

        self.assertTrue(preset_path.is_file(), f"missing preset.json: {preset_path}")
        self.assertTrue(readme_path.is_file(), f"missing README.md: {readme_path}")

        preset_raw = preset_path.read_bytes()
        readme_raw = readme_path.read_bytes()
        self.assertNotIn(b"\r\n", preset_raw, "presets/host-security-strict/preset.json must use LF")
        self.assertNotIn(b"\r\n", readme_raw, "presets/host-security-strict/README.md must use LF")

        readme_text = readme_raw.decode("utf-8").strip()
        self.assertTrue(readme_text, "presets/host-security-strict/README.md must not be empty")
        self.assertTrue(
            readme_text.splitlines()[0].strip() == "# host-security-strict",
            "README.md must start with '# host-security-strict'",
        )
        self.assertIn("--elevated-path", readme_text)
        self.assertIn("official/host-security-basic", readme_text)
        self.assertIn("shell-harness uninstall", readme_text)

        preset_text = preset_raw.decode("utf-8")
        self.assertNotIn("https://", preset_text, "preset.json must not contain https:// URLs")
        self.assertNotIn("http://", preset_text, "preset.json must not contain http:// URLs")

        preset = json.loads(preset_text)
        self.assertIsInstance(preset, dict)
        self.assertEqual(preset.get("version"), 4)
        self.assertEqual(preset.get("scope"), "global")
        self.assertNotIn("pr_gate_required", preset)
        for legacy_key in build_index.LEGACY_V2_PRESET_KEYS:
            self.assertNotIn(legacy_key, preset)
        self.assertTrue(set(preset).issubset(build_index.ALLOWED_V4_PRESET_KEYS))
        for val in _walk_strings(preset):
            self.assertNotRegex(val, URL_SCHEME_RE, f"URL scheme forbidden: {val!r}")
            self.assertNotIn("/", val, f"path separator forbidden in declarative preset: {val!r}")
            self.assertNotIn("\\", val, f"backslash path forbidden in declarative preset: {val!r}")
            self.assertFalse(val.startswith("~"), f"home path forbidden in declarative preset: {val!r}")
            self.assertNotRegex(
                val,
                r"\b(sh|bash|pwsh|powershell|cmd|python3?|node|curl|wget|npm|npx)\s",
                f"executable command forbidden in declarative preset: {val!r}",
            )

        self.assertEqual(
            preset.get("tags"),
            ["security", "host-security", "echelon2", "strict", "supply-chain"],
        )

        self.assertEqual(
            preset.get("presets"),
            [{"app": "official", "name": "host-security-basic"}],
        )

        expected_apps = {
            "untrusted-repo-guard": {"options": {"scan_profile": "echelon2"}},
            "osv-pkg-guard": {"options": {"install_script_mode": "ask_all", "on_offline": "deny"}},
            "host-node-guard": {"options": {"mode": "ask"}},
        }
        apps_cfg = preset.get("apps")
        self.assertEqual(apps_cfg, expected_apps)

        for barrier in ("host-barrier", "coordinator-barrier"):
            self.assertNotIn(barrier, apps_cfg)

        expected_transitive_apps = {
            "engine-self-protection",
            "secrets-guard",
            "destructive-cmd-guard",
            "host-tools-guard",
            "untrusted-repo-guard",
            "osv-pkg-guard",
            "ai-config-guard",
            "host-shell-exec-guard",
            "lockfile-integrity-guard",
            "archive-ingress-guard",
            "host-node-guard",
            "shell-harness",
        }
        index = json.loads((REPO_ROOT / "index.json").read_text(encoding="utf-8"))
        for app_name in expected_transitive_apps:
            manifest_path = REPO_ROOT / "apps" / app_name / "app.json"
            self.assertTrue(manifest_path.is_file(), f"missing E2 app manifest: {manifest_path}")
            self.assertIn(app_name, index.get("apps", {}), f"{app_name} missing from index.json")

        self.assertIn("host-security-strict", index.get("presets", {}))
        meta = index["presets"]["host-security-strict"]
        self.assertEqual(meta.get("version"), 4)
        self.assertEqual(meta.get("scope"), "global")
        self.assertIs(meta.get("default_global"), False)
        self.assertEqual(meta.get("tags"), preset["tags"])
        self.assertEqual(set(meta.get("requires_apps", [])), expected_transitive_apps)
        self.assertEqual(meta.get("sha256"), _sha256(preset_path))
        self.assertEqual(meta.get("readme"), "presets/host-security-strict/README.md")

    def test_app_option_weakening_modes_are_valid(self) -> None:
        apps_dir = REPO_ROOT / "apps"
        manifests = sorted(apps_dir.glob("*/app.json"))
        self.assertTrue(manifests, "expected at least one app manifest")
        invalid: list[str] = []
        def _validate_ow_rule(rule: Any, depth: int = 0) -> bool:
            if isinstance(rule, str):
                return rule in VALID_OPTION_WEAKENING_MODES
            if isinstance(rule, dict):
                mode = rule.get("mode")
                if mode == "rank":
                    order = rule.get("order")
                    return (
                        len(rule) == 2
                        and isinstance(order, list)
                        and bool(order)
                        and not any(isinstance(item, (dict, list)) for item in order)
                    )
                if mode == "object":
                    fields = rule.get("fields")
                    return (
                        depth < 4
                        and len(rule) == 2
                        and isinstance(fields, dict)
                        and bool(fields)
                        and all(
                            isinstance(fk, str) and fk.strip() and _validate_ow_rule(fv, depth + 1)
                            for fk, fv in fields.items()
                        )
                    )
            return False

        for manifest_path in manifests:
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
            raw_ow = manifest.get("option_weakening")
            if raw_ow is None:
                continue
            if not isinstance(raw_ow, dict):
                invalid.append(f"{manifest_path.relative_to(REPO_ROOT)}: option_weakening must be an object")
                continue
            for key, rule in raw_ow.items():
                if not isinstance(key, str) or not key.strip():
                    invalid.append(f"{manifest_path.relative_to(REPO_ROOT)}: empty option_weakening key")
                    continue
                if not _validate_ow_rule(rule):
                    invalid.append(
                        f"{manifest_path.relative_to(REPO_ROOT)}: bad option_weakening[{key!r}]: {rule!r}"
                    )
        self.assertEqual(invalid, [], "\n".join(invalid))


    def test_host_security_preset_readmes_use_real_cli_commands(self) -> None:
        for preset in ("host-security-basic", "host-security-strict"):
            readme = (REPO_ROOT / "presets" / preset / "README.md").read_text(encoding="utf-8")
            self.assertNotIn("preset install", readme, f"{preset}: must not use removed 'preset install'")
            self.assertNotRegex(
                readme,
                r"preset remove.*--global",
                f"{preset}: must not pass --global to 'preset remove'",
            )
            self.assertNotIn(
                "Run `shell-harness uninstall`",
                readme,
                f"{preset}: must not use bare 'shell-harness uninstall'",
            )
            self.assertIn(
                "delivery-gate shell-harness uninstall",
                readme,
                f"{preset}: must document 'delivery-gate shell-harness uninstall'",
            )

    def test_review_dispute_and_ci_rerun_guidance_docs(self) -> None:
        auto_review_path = REPO_ROOT / "apps" / "auto-review" / "AGENTS.md"
        check_run_path = REPO_ROOT / "apps" / "check-run" / "AGENTS.md"
        slot_delivery_path = (
            REPO_ROOT / "apps" / "antigravity" / "bundle" / "skills" / "slot-delivery" / "SKILL.md"
        )
        for path in (auto_review_path, check_run_path, slot_delivery_path):
            self.assertNotIn(b"\r\n", path.read_bytes(), f"{path} must use LF line endings")

        auto_review = auto_review_path.read_text(encoding="utf-8")
        self.assertIn("/pulls/", auto_review)
        self.assertIn("comments", auto_review)
        self.assertIn("/re-review", auto_review)
        self.assertIn("allow_neutral", auto_review)
        self.assertIn("neutral", auto_review)

        check_run = check_run_path.read_text(encoding="utf-8")
        self.assertIn("gh run rerun", check_run)
        self.assertIn("BLOCKED_INFRA", check_run)

        slot_delivery = slot_delivery_path.read_text(encoding="utf-8")
        self.assertIn("/re-review", slot_delivery)
        self.assertIn("gh run rerun", slot_delivery)
        self.assertIn("BLOCKED_INFRA", slot_delivery)

if __name__ == "__main__":
    unittest.main()
