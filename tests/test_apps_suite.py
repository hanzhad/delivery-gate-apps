"""Discover and expose per-app unit tests under apps/*/tests/."""

from __future__ import annotations

import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]


def load_tests(loader: unittest.TestLoader, tests: unittest.TestSuite, pattern: str | None) -> unittest.TestSuite:
    suite = unittest.TestSuite()
    suite.addTests(tests)
    for app_tests_dir in sorted((REPO_ROOT / "apps").glob("*/tests")):
        discovered = loader.discover(
            start_dir=str(app_tests_dir),
            pattern=pattern or "test_*.py",
            top_level_dir=str(app_tests_dir),
        )
        suite.addTests(discovered)
    return suite
