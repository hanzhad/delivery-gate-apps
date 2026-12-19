"""Tests for the auto-review app."""

from __future__ import annotations

import io
import json
import os
import re
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

_APP_DIR = Path(__file__).resolve().parents[1]
_REPO_ROOT = _APP_DIR.parents[1]
for _p in (str(_REPO_ROOT), str(_APP_DIR)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from auto_review import AutoReviewApp, ExecResult, _which_auto_review  # noqa: E402
from shared.dg_proto import serve_stdio  # noqa: E402


class AutoReviewAppTests(unittest.TestCase):
    def test_zero_core_or_adapters_imports(self) -> None:
        src = (_APP_DIR / "auto_review.py").read_text(encoding="utf-8")
        self.assertNotIn("from core", src)
        self.assertNotIn("import core", src)
        self.assertNotIn("from adapters", src)
        self.assertNotIn("import adapters", src)

    def test_health_evaluate_and_wsl_fallback_command(self) -> None:
        cmds: list[list[str]] = []

        def fake_runner(cmd):
            cmds.append(list(cmd))
            if "list" in " ".join(cmd):
                return ExecResult(
                    0,
                    json.dumps({"projects": {"acme/demo": {"enabled": True, "paused": False}}}),
                    "",
                )
            return ExecResult(
                0,
                json.dumps({
                    "tokens": [],
                    "active_harness": "codex",
                    "harnesses": {"codex": {"state": "ready"}},
                }),
                "",
            )

        app = AutoReviewApp(runner=fake_runner)
        head_sha = "a" * 40
        frames = [
            {"api_version": 1, "id": 1, "method": "initialize", "params": {"app": "auto-review"}},
            {
                "api_version": 1,
                "id": 2,
                "method": "reviewer.evaluate",
                "params": {
                    "pr": {
                        "repo": "acme/demo",
                        "number": 5,
                        "head_sha": head_sha,
                        "reviews": [
                            {
                                "author": "acme",
                                "state": "COMMENTED",
                                "commit_oid": head_sha,
                                "submitted_at": "2026-12-15T10:00:00Z",
                                "body": f'<!-- auto-review: {{"sha":"{head_sha}","verdict":"clean"}} -->',
                            }
                        ],
                        "comments": [],
                    },
                    "context": {
                        "repo": "acme/demo",
                        "pr_number": 5,
                        "head_sha": head_sha,
                        "docs_only": False,
                        "is_rollup": False,
                        "options": {"ssh_target": "wsl", "trusted_logins": ["acme"]},
                        "gates": {"allow_commit_status": False, "reviewers": []},
                    },
                },
            },
            {
                "api_version": 1,
                "id": 3,
                "method": "reviewer.format_rollup_bypass_marker",
                "params": {"head_sha": head_sha, "slice_count": 3},
            },
            {"api_version": 1, "id": 4, "method": "shutdown", "params": {}},
        ]
        stdin = io.StringIO("\n".join(json.dumps(f) for f in frames) + "\n")
        stdout = io.StringIO()
        self.assertEqual(serve_stdio(app, stdin=stdin, stdout=stdout), 0)
        resps = [json.loads(ln) for ln in stdout.getvalue().splitlines() if ln.strip()]
        self.assertTrue(all(r["ok"] for r in resps), resps)
        self.assertTrue(resps[0]["result"].get("counts_toward_breaker"))
        self.assertEqual(resps[1]["result"]["status"], "CLEAN")
        self.assertIn("wsl.exe", cmds[0])
        self.assertIn('"slices":3', resps[2]["result"]["marker"])

    def test_findings_and_blocked_infra(self) -> None:
        token_payloads = [
            {"tokens": [{"name": "gh-acme.token", "kind": "forge", "problem": "expired"}]},
            {"tokens": [{"name": "acme-demo.token", "problem": "revoked"}]},
            {"tokens": [{"name": "custom.token", "repo": "acme/demo", "problem": "expired"}]},
            {"tokens": [{"name": "llm.token", "problem": "short"}]},
        ]
        for payload in token_payloads:
            def fake_runner(cmd, _payload=payload):
                if "list" in " ".join(cmd):
                    return ExecResult(
                        0,
                        json.dumps({"projects": {"acme/demo": {"enabled": True, "paused": False}}}),
                        "",
                    )
                return ExecResult(0, json.dumps(_payload), "")

            app = AutoReviewApp(runner=fake_runner)
            resp, _ = app.handle_frame({
                "api_version": 1,
                "id": 1,
                "method": "reviewer.evaluate",
                "params": {
                    "pr": {"repo": "acme/demo", "number": 1, "head_sha": "b" * 40, "reviews": [], "comments": []},
                    "context": {"repo": "acme/demo", "head_sha": "b" * 40, "options": {"ssh_target": "local"}},
                },
            })
            self.assertTrue(resp["ok"])
            self.assertEqual(resp["result"]["status"], "BLOCKED_INFRA", payload)

        # Unrelated owner token with non-"short" problem does not block acme/demo.
        def other_runner(cmd):
            if "list" in " ".join(cmd):
                return ExecResult(0, json.dumps({"projects": {"acme/demo": {"enabled": True, "paused": False}}}), "")
            return ExecResult(0, json.dumps({"tokens": [{"name": "gh-other.token", "problem": "expired"}]}), "")

        app_ok = AutoReviewApp(runner=other_runner)
        resp_ok, _ = app_ok.handle_frame({
            "api_version": 1,
            "id": 2,
            "method": "reviewer.evaluate",
            "params": {
                "pr": {"repo": "acme/demo", "number": 1, "head_sha": "b" * 40, "reviews": [], "comments": []},
                "context": {"repo": "acme/demo", "head_sha": "b" * 40, "options": {"ssh_target": "local"}},
            },
        })
        self.assertTrue(resp_ok["ok"])
        self.assertEqual(resp_ok["result"]["status"], "WAIT")

    def test_env_ssh_target_and_isolation(self) -> None:
        app = AutoReviewApp()
        app.handle_frame({
            "api_version": 1,
            "id": 1,
            "method": "initialize",
            "params": {"app": "auto-review", "env": {"AUTO_REVIEW_SSH_TARGET": "review-host"}},
        })
        self.assertEqual(app._cmd("status", {}, {}), ["ssh", "-T", "review-host", "auto-review status --json"])

        with mock.patch.dict(os.environ, {"AUTO_REVIEW_SSH_TARGET": "env-host"}, clear=False):
            app2 = AutoReviewApp()
            self.assertEqual(app2._cmd("list", {}, {}), ["ssh", "-T", "env-host", "auto-review list --json"])

        repo_url_re = re.compile(r"(?:https://)?github\.com/hanzhad/[^\s\"')]+")
        forbidden = (
            "ws_" + "kind",
            "dev-" + "slots",
            "agent-" + "devcontainers",
            "human-" + "approval",
            "git" + "hub",
        )
        self_test = Path(__file__).resolve()
        for path in sorted(_APP_DIR.rglob("*")):
            if not path.is_file() or "__pycache__" in path.parts or path == self_test:
                continue
            text = repo_url_re.sub("", path.read_text(encoding="utf-8")).lower()
            for needle in forbidden:
                self.assertNotIn(needle, text, f"{needle!r} found in {path}")

    def test_windows_self_shadowing_falls_back_to_wsl(self) -> None:
        app = AutoReviewApp()

        def fake_which(name: str, *_args, **_kwargs) -> str | None:
            if name == "auto-review":
                return sys.executable
            if name == "wsl.exe":
                return r"C:\Windows\System32\wsl.exe"
            return None

        with (
            mock.patch("auto_review._is_windows", return_value=True),
            mock.patch.dict(os.environ, {"PATH": ""}, clear=False),
            mock.patch("auto_review.shutil.which", side_effect=fake_which),
        ):
            cmd = app._cmd("list", {}, {})
        self.assertEqual(cmd, ["wsl.exe", "--", "bash", "-lc", "auto-review list --json"])

    def test_sibling_auto_review_next_to_python_is_not_treated_as_self(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            bin_dir = Path(tmp)
            fake_python = bin_dir / ("python.exe" if os.name == "nt" else "python3")
            fake_python.write_text("", encoding="utf-8")
            cli_name = "auto-review.exe" if os.name == "nt" else "auto-review"
            fake_cli = bin_dir / cli_name
            fake_cli.write_text("", encoding="utf-8")
            if os.name != "nt":
                fake_cli.chmod(0o755)

            with (
                mock.patch("auto_review.sys.executable", str(fake_python)),
                mock.patch.dict(os.environ, {"PATH": str(bin_dir)}, clear=False),
            ):
                found = _which_auto_review()
            self.assertIsNotNone(found)
            self.assertEqual(Path(found).resolve(), fake_cli.resolve())

    def test_windows_cwd_nuitka_binary_ignored_and_falls_back_to_wsl(self) -> None:
        app = AutoReviewApp()
        with tempfile.TemporaryDirectory() as tmp:
            app_dir = Path(tmp) / "app"
            other_dir = Path(tmp) / "other"
            app_dir.mkdir()
            other_dir.mkdir()
            fake_self = app_dir / "auto-review.exe"
            fake_self.write_text("", encoding="utf-8")
            if os.name != "nt":
                fake_self.chmod(0o755)
            fake_python = other_dir / "python.exe"
            fake_python.write_text("", encoding="utf-8")

            orig_cwd = os.getcwd()
            os.chdir(app_dir)
            try:
                with (
                    mock.patch("auto_review._is_windows", return_value=True),
                    mock.patch("auto_review.sys.executable", str(fake_python)),
                    mock.patch("auto_review.sys.argv", [str(fake_python)]),
                    mock.patch.dict(os.environ, {"PATH": str(other_dir)}, clear=False),
                    mock.patch(
                        "auto_review.shutil.which",
                        side_effect=lambda name, *_a, **_kw: (
                            r"C:\Windows\System32\wsl.exe" if name == "wsl.exe" else str(fake_self)
                        ),
                    ),
                ):
                    self.assertIsNone(_which_auto_review())
                    cmd = app._cmd("list", {}, {})
                with (
                    mock.patch("auto_review._is_windows", return_value=True),
                    mock.patch("auto_review.sys.executable", str(fake_python)),
                    mock.patch("auto_review.sys.argv", [str(fake_self)]),
                    mock.patch.dict(os.environ, {"PATH": str(app_dir)}, clear=False),
                ):
                    self.assertIsNone(_which_auto_review())
            finally:
                os.chdir(orig_cwd)
        self.assertEqual(cmd, ["wsl.exe", "--", "bash", "-lc", "auto-review list --json"])

    def _ready_app(self) -> AutoReviewApp:
        def fake_runner(cmd):
            if "list" in " ".join(cmd):
                return ExecResult(
                    0,
                    json.dumps({"projects": {"acme/demo": {"enabled": True, "paused": False}}}),
                    "",
                )
            return ExecResult(0, json.dumps({"tokens": [], "harnesses": {}}), "")

        return AutoReviewApp(runner=fake_runner)

    def _eval_marker(
        self,
        *,
        verdict: str,
        marker_author: str,
        pr_author: str = "alice",
        is_bot: bool = False,
        options: dict | None = None,
        init_options: dict | None = None,
        extra_context: dict | None = None,
    ) -> dict:
        app = self._ready_app()
        if init_options is not None:
            app.handle_frame({
                "api_version": 1,
                "id": 1,
                "method": "initialize",
                "params": {"app": "auto-review", "config": {"repo": "acme/demo", "options": init_options}},
            })
        head_sha = "c" * 40
        ctx: dict = {
            "repo": "acme/demo",
            "head_sha": head_sha,
            "options": {"ssh_target": "local", **(options or {})},
        }
        if extra_context:
            ctx.update(extra_context)
        return app.evaluate({
            "pr": {
                "repo": "acme/demo",
                "number": 9,
                "author": pr_author,
                "head_sha": head_sha,
                "reviews": [
                    {
                        "author": marker_author,
                        "is_bot": is_bot,
                        "state": "COMMENTED",
                        "commit_oid": head_sha,
                        "submitted_at": "2026-12-15T10:00:00Z",
                        "body": f'<!-- auto-review: {{"sha":"{head_sha}","verdict":"{verdict}"}} -->',
                    }
                ],
                "comments": [],
            },
            "context": ctx,
        })

    def test_allow_skipped_low_risk_replaces_docs_only(self) -> None:
        cases = [
            ("default_ignores_docs_only", None, None, {"docs_only": True}, "NEEDS_OWNER"),
            ("explicit_false", {"allow_skipped_low_risk": False}, None, {"docs_only": True}, "NEEDS_OWNER"),
            ("context_true", {"allow_skipped_low_risk": True}, None, None, "CLEAN"),
            ("init_true", None, {"allow_skipped_low_risk": True}, None, "CLEAN"),
        ]
        for label, ctx_opts, init_opts, extra_ctx, expected in cases:
            with self.subTest(case=label):
                merged_ctx_opts = {"trusted_logins": ["review-bot"], **(ctx_opts or {})}
                res = self._eval_marker(
                    verdict="skipped_low_risk",
                    marker_author="review-bot",
                    options=merged_ctx_opts,
                    init_options=init_opts,
                    extra_context=extra_ctx,
                )
                self.assertEqual(res["status"], expected, res)

    def test_trusted_logins_and_non_author_bot_requirement(self) -> None:
        cases = [
            ("omitted_rejects_repo_owner", "acme", "alice", False, None, "WAIT"),
            ("omitted_rejects_pr_author", "alice", "alice", False, None, "WAIT"),
            ("omitted_accepts_non_author_bot", "auto-review[bot]", "alice", True, None, "CLEAN"),
            ("explicit_accepts_listed_login", "ci-reviewer", "alice", False, ["ci-reviewer"], "CLEAN"),
            ("explicit_rejects_unlisted_owner", "acme", "alice", False, ["ci-reviewer"], "WAIT"),
            ("explicit_rejects_unlisted_bot", "auto-review[bot]", "alice", True, ["ci-reviewer"], "WAIT"),
        ]
        for label, marker_author, pr_author, is_bot, trusted_logins, expected in cases:
            with self.subTest(case=label):
                opts = {"trusted_logins": trusted_logins} if trusted_logins is not None else None
                res = self._eval_marker(
                    verdict="clean",
                    marker_author=marker_author,
                    pr_author=pr_author,
                    is_bot=is_bot,
                    options=opts,
                )
                self.assertEqual(res["status"], expected, res)

    def test_manifest_counts_toward_breaker_and_version(self) -> None:
        manifest_path = _APP_DIR / "app.json"
        raw = manifest_path.read_bytes()
        self.assertNotIn(b"\r\n", raw)
        manifest = json.loads(raw.decode("utf-8"))
        self.assertRegex(manifest["version"], r"^\d+\.\d+\.\d+")
        self.assertTrue(manifest.get("counts_toward_breaker"))
        self.assertEqual(
            manifest.get("option_weakening", {}).get("allow_skipped_low_risk"),
            "true",
        )
        prop = manifest["agent"]["options_schema"]["properties"]["allow_skipped_low_risk"]
        self.assertEqual(prop["type"], "boolean")
        self.assertIs(prop["default"], False)
        self.assertEqual(AutoReviewApp.version, "0.3.0")
        self.assertTrue(AutoReviewApp.counts_toward_breaker)


if __name__ == "__main__":
    unittest.main()
