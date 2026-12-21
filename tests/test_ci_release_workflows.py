"""Contract tests for CI and release GitHub Actions workflows."""

from __future__ import annotations

import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
CI_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "ci.yml"
RELEASE_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "release.yml"
NIGHTLY_DRIFT_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "nightly-drift.yml"


def _extract_jobs(workflow_text: str) -> dict[str, str]:
    """Split a GitHub Actions workflow into top-level job blocks."""
    jobs_marker = "\njobs:\n"
    if jobs_marker not in workflow_text:
        return {}
    jobs_body = workflow_text.split(jobs_marker, 1)[1]
    matches = list(re.finditer(r"(?m)^  ([A-Za-z0-9_-]+):\s*$", jobs_body))
    jobs: dict[str, str] = {}
    for index, match in enumerate(matches):
        name = match.group(1)
        start = match.end()
        end = matches[index + 1].start() if index + 1 < len(matches) else len(jobs_body)
        jobs[name] = jobs_body[start:end]
    return jobs


class TestCIAndReleaseWorkflows(unittest.TestCase):
    """Verify CI optimization and release Go verification contracts."""

    def test_ci_workflow_linux_verify_job(self) -> None:
        workflow = CI_WORKFLOW.read_text(encoding="utf-8")
        self.assertNotIn("cache: false", workflow)
        self.assertNotIn("test_app_segregation.py", workflow)
        self.assertNotIn("test_catalog.py", workflow)

        jobs = _extract_jobs(workflow)
        linux_jobs = [body for body in jobs.values() if "runs-on: ubuntu-latest" in body]
        self.assertEqual(len(linux_jobs), 1, "Expected one ubuntu-latest job in ci.yml")
        linux = linux_jobs[0]

        self.assertIn("fetch-depth: 0", linux)
        self.assertIn("uses: actions/setup-go@v5", linux)
        self.assertIn("cache: true", linux)
        self.assertIn("scripts/build_index.py --check", linux)
        self.assertIn("scripts/scan.py --tree .", linux)
        self.assertIn("scripts/scan.py --history", linux)
        self.assertIn("python3 -m compileall -q scripts tests", linux)
        self.assertNotIn("compileall -q apps", linux)
        readme = (REPO_ROOT / "README.md").read_text(encoding="utf-8")
        self.assertIn("python3 -m compileall -q scripts tests", readme)
        self.assertNotIn("compileall -q apps shared", readme)
        self.assertEqual(linux.count("unittest discover -s tests -v"), 1)
        self.assertIn("go vet ./...", linux)
        self.assertEqual(linux.count("go test -race ./..."), 1)
        self.assertIn(
            "CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./apps/...",
            linux,
        )

    def test_ci_workflow_windows_smoke_job(self) -> None:
        workflow = CI_WORKFLOW.read_text(encoding="utf-8")
        jobs = _extract_jobs(workflow)
        windows_jobs = [body for body in jobs.values() if "runs-on: windows-latest" in body]
        self.assertEqual(len(windows_jobs), 1, "Expected one windows-latest job in ci.yml")
        windows = windows_jobs[0]

        self.assertIn("fetch-depth: 1", windows)
        self.assertIn("uses: actions/setup-go@v5", windows)
        self.assertIn("cache: true", windows)
        self.assertIn("go vet ./...", windows)
        self.assertIn(
            "go test ./apps/antigravity/... ./apps/agent-devcontainers-orchestrator/... ./apps/github/...",
            windows,
        )
        self.assertNotIn("unittest", windows)
        self.assertNotIn("setup-python", windows)
        self.assertNotIn("scan.py --history", windows)

    def test_release_workflow_verify_job_runs_go_checks(self) -> None:
        workflow = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        jobs = _extract_jobs(workflow)
        self.assertIn("verify", jobs)
        verify = jobs["verify"]

        self.assertIn("uses: actions/setup-go@v5", verify)
        self.assertIn("cache: true", verify)
        self.assertIn("go vet ./...", verify)
        self.assertIn("go test -race ./...", verify)

    def test_release_workflow_smoke_job_gates_publish(self) -> None:
        workflow = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        jobs = _extract_jobs(workflow)
        self.assertIn("smoke", jobs)
        self.assertIn("publish", jobs)

        job_names = list(jobs.keys())
        self.assertLess(
            job_names.index("smoke"),
            job_names.index("publish"),
            "smoke job must appear before publish job in release.yml",
        )

        smoke = jobs["smoke"]
        self.assertIn("runs-on: ubuntu-latest", smoke)
        self.assertIn("needs: [plan, build-go]", smoke)
        self.assertIn("always()", smoke)
        self.assertIn("needs.plan.outputs.has_changes == 'true'", smoke)
        self.assertIn("uses: actions/download-artifact@v4", smoke)
        self.assertIn("SHA256SUMS.txt", smoke)
        self.assertIn("sha256sum -c SHA256SUMS.txt", smoke)
        self.assertIn("initialize", smoke)
        self.assertIn("shutdown", smoke)
        self.assertIn("api_version", smoke)
        self.assertIn("guard", smoke)

        publish = jobs["publish"]
        self.assertIn("needs: [plan, build-go, smoke]", publish)
        self.assertIn("needs.smoke.result == 'success'", publish)

    def test_release_workflow_has_no_python_or_nuitka_jobs(self) -> None:
        workflow = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        jobs = _extract_jobs(workflow)
        self.assertNotIn("build-python", jobs)
        self.assertNotIn("build_nuitka", workflow)
        self.assertNotIn("nuitka", workflow.lower())
        self.assertNotIn("python_apps", workflow)
        self.assertNotIn("has_python", workflow)

    def test_all_apps_are_go_only_with_no_legacy_python_files(self) -> None:
        declarative_apps = {
            "coordinator-barrier",
            "engine-self-protection",
            "host-barrier",
            "host-tools-guard",
            "secrets-guard",
            "ssh-guard",
            "fast-tests",
            "pin-vault",
            "skill-authoring",
            "test-audit",
            "ui-architecture",
            "ui-delivery",
        }
        app_manifests = sorted((REPO_ROOT / "apps").glob("*/app.json"))
        self.assertEqual(len(app_manifests), 35, "Expected 35 apps under apps/*/app.json")
        self.assertEqual(
            list((REPO_ROOT / "apps").rglob("*.py")),
            [],
            "Legacy Python files under apps/ must be removed after Go cutover",
        )
        self.assertFalse((REPO_ROOT / "scripts" / "build_nuitka.py").exists())
        self.assertFalse((REPO_ROOT / "shared" / "dg_proto.py").exists())
        for manifest_path in app_manifests:
            app_dir = manifest_path.parent
            if app_dir.name not in declarative_apps:
                self.assertTrue((app_dir / "main.go").is_file(), f"Missing main.go in {app_dir.name}")
            raw = manifest_path.read_text(encoding="utf-8")
            self.assertNotIn(".py", raw, f"Legacy .py reference remains in {manifest_path}")

    def test_nightly_drift_workflow_cross_repo_contract(self) -> None:
        self.assertTrue(
            NIGHTLY_DRIFT_WORKFLOW.is_file(),
            "Expected .github/workflows/nightly-drift.yml to exist",
        )
        workflow = NIGHTLY_DRIFT_WORKFLOW.read_text(encoding="utf-8")

        self.assertIn("schedule:", workflow)
        self.assertRegex(workflow, r"""cron:\s*['"]0 3 \* \* \*['"]""")
        self.assertIn("workflow_dispatch:", workflow)

        # Enforce zero Docker-in-Docker usage.
        for forbidden in ("docker build", "docker run", "docker compose", "dockerd", "dind"):
            self.assertNotIn(forbidden, workflow.lower())

        jobs = _extract_jobs(workflow)
        self.assertGreaterEqual(len(jobs), 1, "Expected at least one job in nightly-drift.yml")
        self.assertTrue(
            all("runs-on: ubuntu-latest" in body for body in jobs.values()),
            "All nightly-drift jobs must run on ubuntu-latest",
        )

        self.assertIn("repository: hanzhad/delivery-gate", workflow)
        self.assertIn("delivery-gate", workflow)
        self.assertNotIn("pip install", workflow)
        self.assertIn(
            'go build -trimpath -o "${BIN_DIR}/delivery-gate" ./cmd/delivery-gate',
            workflow,
        )
        self.assertIn("GITHUB_PATH", workflow)
        for app_target in (
            "./apps/antigravity",
            "./apps/antigravity/cmd/guard",
            "./apps/github",
            "./apps/github-issues",
            "./apps/test-writer",
            "./apps/pr-auto-assign",
            "./apps/pr-policy",
            "./apps/diff-budget",
            "./apps/agent-devcontainers-orchestrator",
        ):
            self.assertIn(app_target, workflow)

        self.assertIn("--version --json", workflow)
        self.assertIn("apps/antigravity/app.json", workflow)
        self.assertIn("force_ask", workflow)
        self.assertIn("xef\\xbb\\xbf", workflow.lower())
        self.assertIn("go test -race ./internal/sdk/... ./apps/...", workflow)


if __name__ == "__main__":
    unittest.main()
