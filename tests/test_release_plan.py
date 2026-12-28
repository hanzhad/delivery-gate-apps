"""Tests for incremental release planning, Go packaging, and checksum sync."""

from __future__ import annotations

import copy
import hashlib
import json
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock
import zipfile
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT / "scripts") not in sys.path:
    sys.path.insert(0, str(REPO_ROOT / "scripts"))

import build_index  # noqa: E402
import release_plan  # noqa: E402
import sync_release_checksums  # noqa: E402


def _write_app(root: Path, name: str, *, runtime: str = "python", extra_cmd: str = "") -> Path:
    app_dir = root / "apps" / name
    app_dir.mkdir(parents=True, exist_ok=True)
    if runtime == "declarative":
        manifest = {
            "schema": 1,
            "name": name,
            "version": "0.5.3",
            "api_version": 1,
            "kind": "guard",
            "provides": ["guard"],
            "scopes": ["global", "project"],
            "summary": f"Declarative guard app {name}.",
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
        }
        (app_dir / "app.json").write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
        (app_dir / "README.md").write_text(f"# {name}\n", encoding="utf-8")
        (app_dir / "AGENTS.md").write_text(f"# {name}\n\nGuard rules.\n", encoding="utf-8")
        return app_dir
    manifest = {
        "schema": 1,
        "name": name,
        "version": "0.5.3",
        "api_version": 1,
        "kind": "hooks",
        "provides": ["hooks"],
        "summary": f"Test app {name}.",
        "tags": [name],
        "artifacts": {
            "windows-amd64": {
                "url": f"https://github.com/acme/apps/releases/download/v0.5.3/{name}-0.5.3-windows-amd64.zip",
                "sha256": "a" * 64,
                "entrypoint": f"{name}.exe",
            },
            "linux-amd64": {
                "url": f"https://github.com/acme/apps/releases/download/v0.5.3/{name}-0.5.3-linux-amd64.tar.gz",
                "sha256": "b" * 64,
                "entrypoint": name,
            },
            "darwin-arm64": {
                "url": f"https://github.com/acme/apps/releases/download/v0.5.3/{name}-0.5.3-darwin-arm64.tar.gz",
                "sha256": "c" * 64,
                "entrypoint": name,
            },
        },
    }
    (app_dir / "app.json").write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))
    (app_dir / "README.md").write_text(f"# {name}\n", encoding="utf-8")
    if runtime == "go":
        if extra_cmd:
            cmd_dir = app_dir / "cmd" / extra_cmd
            cmd_dir.mkdir(parents=True, exist_ok=True)
            (cmd_dir / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
        else:
            (app_dir / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
    else:
        (app_dir / f"{name.replace('-', '_')}.py").write_text("print('ok')\n", encoding="utf-8")
    return app_dir


class ReleasePlanTests(unittest.TestCase):
    def test_detect_app_runtime_and_discover_apps(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_app(root, "alpha-go", runtime="go")
            _write_app(root, "beta-cmd", runtime="go", extra_cmd="beta-cmd")
            _write_app(root, "gamma-py", runtime="python")

            self.assertEqual(release_plan.detect_app_runtime(root / "apps" / "alpha-go"), "go")
            self.assertEqual(release_plan.detect_app_runtime(root / "apps" / "beta-cmd"), "go")
            self.assertEqual(release_plan.detect_app_runtime(root / "apps" / "gamma-py"), "python")
            self.assertEqual(
                release_plan.discover_apps(root),
                {"alpha-go": "go", "beta-cmd": "go", "gamma-py": "python"},
            )

    def test_plan_release_filters_changed_and_shared_paths(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_app(root, "alpha-go", runtime="go")
            _write_app(root, "beta-go", runtime="go", extra_cmd="beta-go")
            _write_app(root, "gamma-py", runtime="python")
            _write_app(root, "delta-py", runtime="python")

            single = release_plan.plan_release(root, ["apps/alpha-go/main.go", "README.md"])
            self.assertEqual(single["go_apps"], ["alpha-go"])
            self.assertEqual(single["python_apps"], [])
            self.assertTrue(single["has_go"])
            self.assertFalse(single["has_python"])
            self.assertTrue(single["has_changes"])

            go_shared = release_plan.plan_release(root, ["go.sum"])
            self.assertEqual(go_shared["go_apps"], ["alpha-go", "beta-go"])
            self.assertEqual(go_shared["python_apps"], [])

            gomod = release_plan.plan_release(root, ["go.mod"])
            self.assertEqual(gomod["go_apps"], ["alpha-go", "beta-go"])
            self.assertEqual(gomod["python_apps"], [])

            py_shared = release_plan.plan_release(root, ["shared/dg_proto.py"])
            self.assertEqual(py_shared["go_apps"], [])
            self.assertEqual(py_shared["changed_apps"], [])
            self.assertFalse(py_shared["has_changes"])

            none_changed = release_plan.plan_release(
                root, ["README.md", "presets/github-default/preset.json", "apps/ghost/main.go"]
            )
            self.assertEqual(none_changed["changed_apps"], [])
            self.assertFalse(none_changed["has_changes"])

            forced = release_plan.plan_release(root, [], force_all=True)
            self.assertEqual(forced["go_apps"], ["alpha-go", "beta-go"])
            self.assertEqual(forced["python_apps"], ["delta-py", "gamma-py"])
            self.assertTrue(forced["has_changes"])

    def test_merge_index_preserves_unchanged_apps(self) -> None:
        previous = {
            "schema": 1,
            "name": "official",
            "apps": {
                "alpha": {
                    "version": "0.5.3",
                    "artifacts": {
                        "linux-amd64": {
                            "url": "https://example.invalid/v0.5.3/alpha-0.5.3-linux-amd64.tar.gz",
                            "sha256": "1" * 64,
                            "entrypoint": "alpha",
                        }
                    },
                },
                "beta": {
                    "version": "0.5.3",
                    "artifacts": {
                        "linux-amd64": {
                            "url": "https://example.invalid/v0.5.3/beta-0.5.3-linux-amd64.tar.gz",
                            "sha256": "2" * 64,
                            "entrypoint": "beta",
                        }
                    },
                },
            },
            "presets": {"github-default": {"version": 3}},
        }
        snapshot = copy.deepcopy(previous)
        updated_beta = {
            "version": "0.6.0",
            "artifacts": {
                "linux-amd64": {
                    "url": "https://example.invalid/v0.6.0/beta-0.6.0-linux-amd64.tar.gz",
                    "sha256": "9" * 64,
                    "entrypoint": "beta",
                }
            },
        }
        merged = release_plan.merge_index(previous, {"beta": updated_beta})
        self.assertEqual(previous, snapshot)
        self.assertEqual(merged["apps"]["alpha"], snapshot["apps"]["alpha"])
        self.assertEqual(merged["apps"]["beta"]["version"], "0.6.0")
        self.assertEqual(merged["apps"]["beta"]["artifacts"]["linux-amd64"]["sha256"], "9" * 64)
        self.assertEqual(merged["presets"], snapshot["presets"])

        with tempfile.TemporaryDirectory() as tmp:
            prev_path = Path(tmp) / "prev.json"
            upd_path = Path(tmp) / "upd.json"
            out_path = Path(tmp) / "out.json"
            prev_path.write_text(json.dumps(previous), encoding="utf-8")
            upd_path.write_text(json.dumps({"apps": {"beta": updated_beta}}), encoding="utf-8")
            rc = release_plan.main(
                [
                    "merge-index",
                    "--previous",
                    str(prev_path),
                    "--updated",
                    str(upd_path),
                    "--out",
                    str(out_path),
                ]
            )
            self.assertEqual(rc, 0)
            self.assertEqual(json.loads(out_path.read_text(encoding="utf-8")), merged)

    def test_go_build_targets_and_cross_compile_packaging(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            app_dir = _write_app(root, "starter", runtime="go")
            (app_dir / "AGENTS.md").write_text("# starter\n", encoding="utf-8")
            out_dir = Path(tmp) / "dist"

            self.assertEqual(
                release_plan.go_build_targets(app_dir, "starter"),
                [("starter", "./apps/starter")],
            )

            calls: list[tuple[list[str], dict[str, str]]] = []

            def fake_runner(cmd: list[str], cwd: Path, env: dict[str, str]) -> None:
                calls.append((cmd, {"CGO_ENABLED": env["CGO_ENABLED"], "GOOS": env["GOOS"], "GOARCH": env["GOARCH"]}))
                out_flag_idx = cmd.index("-o") + 1
                target = Path(cmd[out_flag_idx])
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(f"binary:{env['GOOS']}:{env['GOARCH']}".encode("utf-8"))

            results = release_plan.build_go_app(
                root, "starter", "0.6.0", out_dir, runner=fake_runner
            )
            self.assertEqual(len(results), 3)
            self.assertEqual(len(calls), 3)
            for _cmd, env_info in calls:
                self.assertEqual(env_info["CGO_ENABLED"], "0")
            combos = {(env_info["GOOS"], env_info["GOARCH"]) for _cmd, env_info in calls}
            self.assertEqual(
                combos,
                {("linux", "amd64"), ("windows", "amd64"), ("darwin", "arm64")},
            )

            by_name = {p.name: (p, digest) for p, digest in results}
            win_path, win_digest = by_name["starter-0.6.0-windows-amd64.zip"]
            self.assertEqual(hashlib.sha256(win_path.read_bytes()).hexdigest(), win_digest)
            with zipfile.ZipFile(win_path) as zf:
                names = set(zf.namelist())
                self.assertIn("starter.exe", names)
                self.assertIn("app.json", names)
                self.assertIn("AGENTS.md", names)

            lin_path, lin_digest = by_name["starter-0.6.0-linux-amd64.tar.gz"]
            self.assertEqual(hashlib.sha256(lin_path.read_bytes()).hexdigest(), lin_digest)
            with tarfile.open(lin_path, "r:gz") as tf:
                names = set(tf.getnames())
                self.assertIn("starter", names)
                self.assertIn("app.json", names)
                self.assertIn("AGENTS.md", names)

    def test_build_go_app_packages_readme_and_non_test_go_sources(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            app_dir = _write_app(root, "starter", runtime="go")
            readme_text = "# starter\n\nUsage details.\n"
            main_go_text = "package main\nfunc main() {}\n"
            helper_go_text = "package main\nfunc main() { println(\"helper\") }\n"
            (app_dir / "AGENTS.md").write_text("# starter\n", encoding="utf-8")
            (app_dir / "README.md").write_text(readme_text, encoding="utf-8")
            (app_dir / "main.go").write_text(main_go_text, encoding="utf-8")
            (app_dir / "main_test.go").write_text(
                "package main\nimport \"testing\"\nfunc TestStarter(t *testing.T) {}\n",
                encoding="utf-8",
            )
            helper_dir = app_dir / "cmd" / "helper"
            helper_dir.mkdir(parents=True, exist_ok=True)
            (helper_dir / "main.go").write_text(helper_go_text, encoding="utf-8")
            out_dir = Path(tmp) / "dist"

            def fake_runner(cmd: list[str], cwd: Path, env: dict[str, str]) -> None:
                out_flag_idx = cmd.index("-o") + 1
                target = Path(cmd[out_flag_idx])
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(b"stub-binary")

            results = release_plan.build_go_app(
                root, "starter", "0.6.0", out_dir, runner=fake_runner
            )
            by_name = {p.name: p for p, _digest in results}

            win_path = by_name["starter-0.6.0-windows-amd64.zip"]
            with zipfile.ZipFile(win_path) as zf:
                zip_names = set(zf.namelist())
                self.assertIn("README.md", zip_names)
                self.assertIn("src/main.go", zip_names)
                self.assertIn("src/cmd/helper/main.go", zip_names)
                self.assertNotIn("src/main_test.go", zip_names)
                self.assertNotIn("main_test.go", zip_names)
                self.assertEqual(zf.read("README.md").decode("utf-8"), readme_text)
                self.assertEqual(zf.read("src/main.go").decode("utf-8"), main_go_text)
                self.assertEqual(zf.read("src/cmd/helper/main.go").decode("utf-8"), helper_go_text)

            lin_path = by_name["starter-0.6.0-linux-amd64.tar.gz"]
            with tarfile.open(lin_path, "r:gz") as tf:
                tar_names = set(tf.getnames())
                self.assertIn("README.md", tar_names)
                self.assertIn("src/main.go", tar_names)
                self.assertIn("src/cmd/helper/main.go", tar_names)
                self.assertNotIn("src/main_test.go", tar_names)
                self.assertNotIn("main_test.go", tar_names)
                self.assertEqual(tf.extractfile("README.md").read().decode("utf-8"), readme_text)
                self.assertEqual(tf.extractfile("src/main.go").read().decode("utf-8"), main_go_text)
                self.assertEqual(
                    tf.extractfile("src/cmd/helper/main.go").read().decode("utf-8"),
                    helper_go_text,
                )

    def test_build_go_app_rejects_symlinked_readme_and_go_sources(self) -> None:
        def fake_runner(cmd: list[str], cwd: Path, env: dict[str, str]) -> None:
            out_flag_idx = cmd.index("-o") + 1
            target = Path(cmd[out_flag_idx])
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(b"stub-binary")

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo-readme"
            app_dir = _write_app(root, "starter", runtime="go")
            outside_md = Path(tmp) / "outside.md"
            outside_md.write_text("# external\n", encoding="utf-8")
            (app_dir / "README.md").unlink()
            (app_dir / "README.md").symlink_to(outside_md)
            with self.assertRaises(RuntimeError):
                release_plan.build_go_app(
                    root, "starter", "0.6.0", Path(tmp) / "dist-readme", runner=fake_runner
                )

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo-go-root"
            app_dir = _write_app(root, "starter", runtime="go")
            outside_go = Path(tmp) / "outside.go"
            outside_go.write_text("package main\n", encoding="utf-8")
            (app_dir / "helper.go").symlink_to(outside_go)
            with self.assertRaises(RuntimeError):
                release_plan.build_go_app(
                    root, "starter", "0.6.0", Path(tmp) / "dist-go-root", runner=fake_runner
                )

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo-go-nested"
            app_dir = _write_app(root, "starter", runtime="go")
            outside_go = Path(tmp) / "outside_nested.go"
            outside_go.write_text("package main\nfunc main() {}\n", encoding="utf-8")
            helper_dir = app_dir / "cmd" / "helper"
            helper_dir.mkdir(parents=True, exist_ok=True)
            (helper_dir / "main.go").symlink_to(outside_go)
            with self.assertRaises(RuntimeError):
                release_plan.build_go_app(
                    root, "starter", "0.6.0", Path(tmp) / "dist-go-nested", runner=fake_runner
                )

    def test_git_previous_tag_and_cli_github_output(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            repo.mkdir()

            def git(*args: str) -> None:
                subprocess.run(
                    ["git", *args],
                    cwd=repo,
                    check=True,
                    stdout=subprocess.PIPE,
                    stderr=subprocess.PIPE,
                )

            git("init")
            git("config", "user.name", "Test")
            git("config", "user.email", "test@example.com")
            _write_app(repo, "alpha-go", runtime="go")
            _write_app(repo, "gamma-py", runtime="python")
            git("add", ".")
            git("commit", "-m", "initial")
            git("tag", "v0.1.0")

            (repo / "apps" / "alpha-go" / "main.go").write_text(
                "package main\nfunc main() { println(1) }\n", encoding="utf-8"
            )
            git("add", ".")
            git("commit", "-m", "update alpha-go")
            git("tag", "v0.2.0")

            self.assertEqual(release_plan.find_previous_tag(repo, current_tag="v0.2.0"), "v0.1.0")
            changed = release_plan.git_changed_files(repo, "v0.1.0", "HEAD")
            self.assertEqual(changed, ["apps/alpha-go/main.go"])

            gh_out = Path(tmp) / "github_output.txt"
            rc = release_plan.main(
                [
                    "plan",
                    "--root",
                    str(repo),
                    "--tag",
                    "v0.2.0",
                    "--github-output",
                    str(gh_out),
                ]
            )
            self.assertEqual(rc, 0)
            lines = dict(
                line.split("=", 1)
                for line in gh_out.read_text(encoding="utf-8").splitlines()
                if "=" in line
            )
            self.assertEqual(lines["prev_tag"], "v0.1.0")
            self.assertEqual(lines["go_apps"], "alpha-go")
            self.assertEqual(lines["python_apps"], "")
            self.assertEqual(lines["has_go"], "true")
            self.assertEqual(lines["has_python"], "false")
            self.assertEqual(lines["has_changes"], "true")

    def test_incremental_sync_preserves_unchanged_manifests_and_index(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            github_before = (copy_root / "apps" / "github" / "app.json").read_bytes()
            github_manifest_before = json.loads(github_before.decode("utf-8"))

            d_win = "1" * 64
            d_lin = "2" * 64
            d_mac = "3" * 64
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            sums_file.write_text(
                f"{d_win}  starter-0.9.5-windows-amd64.zip\n"
                f"{d_lin}  starter-0.9.5-linux-amd64.tar.gz\n"
                f"{d_mac}  starter-0.9.5-darwin-arm64.tar.gz\n",
                encoding="utf-8",
            )

            updated = sync_release_checksums.sync_release_checksums(
                copy_root,
                tag="v0.9.5",
                checksums_path=sums_file,
                repo="acme/apps",
                incremental=True,
            )
            self.assertEqual(
                updated,
                [copy_root / "apps" / "starter" / "app.json", copy_root / "index.json"],
            )
            self.assertEqual((copy_root / "apps" / "github" / "app.json").read_bytes(), github_before)

            starter_after = json.loads(
                (copy_root / "apps" / "starter" / "app.json").read_text(encoding="utf-8")
            )
            self.assertEqual(starter_after["version"], "0.9.5")
            self.assertEqual(starter_after["artifacts"]["linux-amd64"]["sha256"], d_lin)

            ok, msg = build_index.check_index(copy_root, repo="acme/apps")
            self.assertTrue(ok, msg)
            index = json.loads((copy_root / "index.json").read_text(encoding="utf-8"))
            self.assertEqual(index["apps"]["starter"]["version"], "0.9.5")
            self.assertEqual(index["apps"]["github"]["version"], github_manifest_before["version"])
            self.assertEqual(
                index["apps"]["github"]["artifacts"], github_manifest_before["artifacts"]
            )

    def test_incremental_sync_rejects_partial_platforms_atomically(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            starter_before = (copy_root / "apps" / "starter" / "app.json").read_bytes()
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            sums_file.write_text(
                f"{'1' * 64}  starter-0.9.5-linux-amd64.tar.gz\n",
                encoding="utf-8",
            )
            with self.assertRaises(ValueError):
                sync_release_checksums.sync_release_checksums(
                    copy_root,
                    tag="v0.9.5",
                    checksums_path=sums_file,
                    repo="acme/apps",
                    incremental=True,
                )
            self.assertEqual(
                (copy_root / "apps" / "starter" / "app.json").read_bytes(), starter_before
            )

    def test_release_workflow_supports_incremental_go_only_builds(self) -> None:
        workflow = (REPO_ROOT / ".github" / "workflows" / "release.yml").read_text(encoding="utf-8")
        self.assertIn("force_all:", workflow)
        self.assertIn("\n  plan:\n", workflow)
        self.assertIn("\n  build-go:\n", workflow)
        self.assertNotIn("\n  build-python:\n", workflow)
        self.assertIn("scripts/release_plan.py plan", workflow)
        self.assertIn("scripts/release_plan.py build-go", workflow)
        self.assertNotIn("scripts/build_nuitka.py", workflow)
        self.assertIn("--incremental", workflow)

    def test_declarative_guard_runtime_and_release_plan(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_app(root, "alpha-go", runtime="go")
            _write_app(root, "gamma-py", runtime="python")
            _write_app(root, "demo-guard", runtime="declarative")

            self.assertEqual(
                release_plan.detect_app_runtime(root / "apps" / "demo-guard"),
                "declarative",
            )
            self.assertEqual(
                release_plan.discover_apps(root),
                {
                    "alpha-go": "go",
                    "demo-guard": "declarative",
                    "gamma-py": "python",
                },
            )

            only_guard = release_plan.plan_release(root, ["apps/demo-guard/app.json"])
            self.assertEqual(only_guard["go_apps"], [])
            self.assertEqual(only_guard["python_apps"], [])
            self.assertFalse(only_guard["has_go"])
            self.assertFalse(only_guard["has_python"])

            forced = release_plan.plan_release(root, [], force_all=True)
            self.assertEqual(forced["go_apps"], ["alpha-go"])
            self.assertEqual(forced["python_apps"], ["gamma-py"])
            self.assertNotIn("demo-guard", forced["go_apps"])
            self.assertNotIn("demo-guard", forced["python_apps"])

    def test_repo_discovers_all_20_apps_as_go(self) -> None:
        discovered = release_plan.discover_apps(REPO_ROOT)
        self.assertEqual(len(discovered), 45)
        declarative_apps = {name for name, rt in discovered.items() if rt == "declarative"}
        go_apps = {name for name, rt in discovered.items() if rt == "go"}
        self.assertEqual(
            declarative_apps,
            {
                "coordinator-barrier",
                "engine-self-protection",
                "host-barrier",
                "ssh-guard",
                "secrets-guard",
                "fast-tests",
                "pr-slicing",
                "skill-authoring",
                "test-audit",
                "ui-architecture",
                "ui-delivery",
            },
        )
        self.assertEqual(len(go_apps), 34)

    def test_build_go_cli_use_manifest_version_builds_each_app_with_own_version(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            out_dir = Path(tmp) / "dist"
            for name, version in (("alpha-go", "1.2.3"), ("beta-go", "0.4.5")):
                app_dir = _write_app(root, name, runtime="go")
                manifest_path = app_dir / "app.json"
                manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
                manifest["version"] = version
                manifest_path.write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))

            def fake_subproc_run(cmd: list[str], cwd: str | None = None, env: dict[str, str] | None = None, check: bool = False) -> None:
                out_flag_idx = cmd.index("-o") + 1
                target = Path(cmd[out_flag_idx])
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(b"stub-binary")

            with mock.patch.object(release_plan.subprocess, "run", side_effect=fake_subproc_run):
                rc = release_plan.main(
                    [
                        "build-go",
                        "--root",
                        str(root),
                        "--use-manifest-version",
                        "--out-dir",
                        str(out_dir),
                        "--apps",
                        "alpha-go",
                        "beta-go",
                    ]
                )
            self.assertEqual(rc, 0)
            expected_archives = {
                "alpha-go-1.2.3-linux-amd64.tar.gz",
                "alpha-go-1.2.3-windows-amd64.zip",
                "alpha-go-1.2.3-darwin-arm64.tar.gz",
                "beta-go-0.4.5-linux-amd64.tar.gz",
                "beta-go-0.4.5-windows-amd64.zip",
                "beta-go-0.4.5-darwin-arm64.tar.gz",
            }
            for archive_name in expected_archives:
                self.assertTrue((out_dir / archive_name).is_file(), f"missing {archive_name}")

            sums_lines = (out_dir / "SHA256SUMS-go.txt").read_text(encoding="utf-8").splitlines()
            recorded_names = {line.split(None, 1)[1].strip() for line in sums_lines if line.strip()}
            self.assertEqual(recorded_names, expected_archives)

    def test_build_go_cli_requires_version_without_use_manifest_version(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            out_dir = Path(tmp) / "dist"
            _write_app(root, "alpha-go", runtime="go")
            with self.assertRaises(SystemExit) as ctx:
                release_plan.main(
                    [
                        "build-go",
                        "--root",
                        str(root),
                        "--out-dir",
                        str(out_dir),
                        "--apps",
                        "alpha-go",
                    ]
                )
            self.assertNotEqual(ctx.exception.code, 0)

    def test_build_go_cli_with_explicit_version_uses_passed_version(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            out_dir = Path(tmp) / "dist"
            app_dir = _write_app(root, "alpha-go", runtime="go")
            manifest_path = app_dir / "app.json"
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
            manifest["version"] = "1.2.3"
            manifest_path.write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))

            def fake_subproc_run(cmd: list[str], cwd: str | None = None, env: dict[str, str] | None = None, check: bool = False) -> None:
                out_flag_idx = cmd.index("-o") + 1
                target = Path(cmd[out_flag_idx])
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(b"stub-binary")

            with mock.patch.object(release_plan.subprocess, "run", side_effect=fake_subproc_run):
                rc = release_plan.main(
                    [
                        "build-go",
                        "--root",
                        str(root),
                        "--version",
                        "9.8.7",
                        "--out-dir",
                        str(out_dir),
                        "--apps",
                        "alpha-go",
                    ]
                )
            self.assertEqual(rc, 0)
            self.assertTrue((out_dir / "alpha-go-9.8.7-linux-amd64.tar.gz").is_file())
            self.assertFalse((out_dir / "alpha-go-1.2.3-linux-amd64.tar.gz").exists())

    def test_release_workflow_uses_per_app_version_flags(self) -> None:
        workflow = (REPO_ROOT / ".github" / "workflows" / "release.yml").read_text(encoding="utf-8")
        build_go_section = workflow.split("\n  build-go:\n", 1)[1].split("\n  smoke:\n", 1)[0]
        publish_section = workflow.split("\n  publish:\n", 1)[1]
        self.assertIn("--use-manifest-version", build_go_section)
        self.assertIn("--preserve-app-versions", publish_section)


if __name__ == "__main__":
    unittest.main()
