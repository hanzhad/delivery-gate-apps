"""Contract tests for CI and release GitHub Actions workflows."""

from __future__ import annotations

import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
CI_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "ci.yml"
RELEASE_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "release.yml"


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


if __name__ == "__main__":
    unittest.main()
