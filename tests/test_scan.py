"""Tests for scripts/scan.py history scanning."""

from __future__ import annotations

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
SCAN_SCRIPT = REPO_ROOT / "scripts" / "scan.py"
CLEAN_EMAIL = "bot@example.com"
PERSONAL_EMAIL = "@".join(("dev", "personal.invalid"))


def _git(repo: Path, *args: str, email: str = CLEAN_EMAIL) -> subprocess.CompletedProcess[str]:
    env = dict(os.environ)
    env.update(
        {
            "GIT_AUTHOR_NAME": "Test User",
            "GIT_AUTHOR_EMAIL": email,
            "GIT_COMMITTER_NAME": "Test User",
            "GIT_COMMITTER_EMAIL": email,
        }
    )
    return subprocess.run(
        ["git", "-c", "commit.gpgsign=false", *args],
        cwd=repo,
        env=env,
        capture_output=True,
        text=True,
        check=True,
    )


def _create_repo_with_dirty_unmerged_branch(repo: Path) -> None:
    _git(repo, "init", "-b", "main")
    (repo / "clean.txt").write_text("clean content\n", encoding="utf-8")
    _git(repo, "add", "clean.txt")
    _git(repo, "commit", "-m", "chore: initial clean commit")

    _git(repo, "checkout", "-b", "dirty-branch")
    (repo / "dirty.txt").write_text("branch change\n", encoding="utf-8")
    _git(repo, "add", "dirty.txt")
    _git(repo, "commit", "-m", "chore: commit with personal email", email=PERSONAL_EMAIL)

    _git(repo, "checkout", "main")


class ScanHistoryTests(unittest.TestCase):
    def test_history_without_range_scans_only_head(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            _create_repo_with_dirty_unmerged_branch(repo)

            head_scan = subprocess.run(
                [sys.executable, str(SCAN_SCRIPT), "--history"],
                cwd=repo,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(
                head_scan.returncode,
                0,
                f"expected 0 findings on clean HEAD, got stdout={head_scan.stdout!r} stderr={head_scan.stderr!r}",
            )
            self.assertIn("findings: 0", head_scan.stdout)

            dirty_scan = subprocess.run(
                [sys.executable, str(SCAN_SCRIPT), "--history", "--range", "main..dirty-branch"],
                cwd=repo,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(
                dirty_scan.returncode,
                1,
                f"expected findings on dirty-branch, got stdout={dirty_scan.stdout!r} stderr={dirty_scan.stderr!r}",
            )
            self.assertIn("email", dirty_scan.stdout)


if __name__ == "__main__":
    unittest.main()
