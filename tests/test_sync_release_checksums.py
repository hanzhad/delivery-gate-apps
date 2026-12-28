"""Tests for scripts/sync_release_checksums.py."""

from __future__ import annotations

import hashlib
import json
import re
import shutil
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT / "scripts") not in sys.path:
    sys.path.insert(0, str(REPO_ROOT / "scripts"))

import build_index  # noqa: E402
import sync_release_checksums  # noqa: E402


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _build_full_checksums(root: Path, version: str) -> tuple[str, dict[tuple[str, str], tuple[str, str]]]:
    lines: list[str] = []
    expected: dict[tuple[str, str], tuple[str, str]] = {}
    for app_json in sorted((root / "apps").glob("*/app.json")):
        app_name = app_json.parent.name
        manifest = json.loads(app_json.read_text(encoding="utf-8"))
        for plat in sorted(manifest.get("artifacts", {})):
            ext = "zip" if plat.startswith("windows") else "tar.gz"
            filename = f"{app_name}-{version}-{plat}.{ext}"
            digest = hashlib.sha256(f"{app_name}:{version}:{plat}".encode("utf-8")).hexdigest()
            expected[(app_name, plat)] = (filename, digest)
            lines.append(f"{digest}  {filename}")
    return "\n".join(lines) + "\n", expected


class SyncReleaseChecksumsTests(unittest.TestCase):
    def test_normalize_tag_accepts_prefixed_and_bare_versions(self) -> None:
        self.assertEqual(sync_release_checksums.normalize_tag("v0.4.0"), ("v0.4.0", "0.4.0"))
        self.assertEqual(sync_release_checksums.normalize_tag("0.4.0"), ("v0.4.0", "0.4.0"))
        self.assertEqual(
            sync_release_checksums.normalize_tag("v1.2.3-rc.1"),
            ("v1.2.3-rc.1", "1.2.3-rc.1"),
        )
        for bad in ("", "latest", "v1.2", "release-0.4.0"):
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    sync_release_checksums.normalize_tag(bad)

    def test_parse_checksums_file_parses_standard_and_binary_lines(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            d1 = "A" * 64
            d2 = "b" * 64
            sums_file.write_text(
                "\n"
                f"{d1}  github-0.4.0-linux-amd64.tar.gz\n"
                f"{d2} *github-0.4.0-windows-amd64.zip\n"
                "\n",
                encoding="utf-8",
            )
            parsed = sync_release_checksums.parse_checksums_file(
                sums_file, expected_version="0.4.0"
            )
            self.assertEqual(
                parsed[("github", "linux-amd64")],
                ("github-0.4.0-linux-amd64.tar.gz", d1.lower()),
            )
            self.assertEqual(
                parsed[("github", "windows-amd64")],
                ("github-0.4.0-windows-amd64.zip", d2.lower()),
            )

    def test_parse_checksums_file_rejects_invalid_entries(self) -> None:
        valid_digest = "c" * 64
        cases = {
            "empty": "",
            "missing_filename": f"{valid_digest}\n",
            "short_digest": "abcd  github-0.4.0-linux-amd64.tar.gz\n",
            "non_hex_digest": f"{'g' * 64}  github-0.4.0-linux-amd64.tar.gz\n",
            "bad_filename": f"{valid_digest}  not-a-release-archive.bin\n",
            "wrong_ext_for_windows": f"{valid_digest}  github-0.4.0-windows-amd64.tar.gz\n",
            "wrong_ext_for_linux": f"{valid_digest}  github-0.4.0-linux-amd64.zip\n",
            "version_mismatch": f"{valid_digest}  github-0.3.0-linux-amd64.tar.gz\n",
            "duplicate_entry": (
                f"{valid_digest}  github-0.4.0-linux-amd64.tar.gz\n"
                f"{valid_digest}  github-0.4.0-linux-amd64.tar.gz\n"
            ),
        }
        with tempfile.TemporaryDirectory() as tmp:
            for name, content in cases.items():
                with self.subTest(case=name):
                    sums_file = Path(tmp) / f"{name}.txt"
                    sums_file.write_text(content, encoding="utf-8")
                    with self.assertRaises(ValueError):
                        sync_release_checksums.parse_checksums_file(
                            sums_file, expected_version="0.4.0"
                        )

    def test_sync_updates_manifests_preserves_lf_and_rebuilds_index(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            sums_text, expected = _build_full_checksums(copy_root, "0.9.0")
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            sums_file.write_text(sums_text, encoding="utf-8")

            updated = sync_release_checksums.sync_release_checksums(
                copy_root,
                tag="v0.9.0",
                checksums_path=sums_file,
                repo="acme/apps",
            )
            self.assertIn(copy_root / "index.json", updated)

            for app_json in sorted((copy_root / "apps").glob("*/app.json")):
                raw = app_json.read_bytes()
                self.assertNotIn(b"\r\n", raw, f"{app_json} must preserve LF newlines")
                self.assertTrue(raw.endswith(b"\n"), f"{app_json} must end with LF")

                app_name = app_json.parent.name
                manifest = json.loads(raw.decode("utf-8"))
                self.assertEqual(manifest["version"], "0.9.0")
                for plat, art in manifest.get("artifacts", {}).items():
                    filename, digest = expected[(app_name, plat)]
                    self.assertEqual(
                        art["url"],
                        f"https://github.com/acme/apps/releases/download/v0.9.0/{filename}",
                    )
                    self.assertEqual(art["sha256"], digest)

            index_path = copy_root / "index.json"
            index_raw = index_path.read_bytes()
            self.assertNotIn(b"\r\n", index_raw, "index.json must preserve LF newlines")
            ok, msg = build_index.check_index(copy_root, repo="acme/apps")
            self.assertTrue(ok, msg)

            index = json.loads(index_raw.decode("utf-8"))
            for app_name, entry in index["apps"].items():
                app_json = copy_root / "apps" / app_name / "app.json"
                self.assertEqual(entry["version"], "0.9.0")
                self.assertEqual(entry["manifest_sha256"], _sha256(app_json))
                for plat, art in entry["artifacts"].items():
                    filename, digest = expected[(app_name, plat)]
                    self.assertEqual(art["sha256"], digest)
                    self.assertTrue(art["url"].endswith(f"/v0.9.0/{filename}"))

    def test_sync_rejects_missing_checksum_without_partial_writes(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            before_bytes = {
                p.relative_to(copy_root): p.read_bytes()
                for p in sorted((copy_root / "apps").glob("*/app.json"))
            }

            sums_text, _expected = _build_full_checksums(copy_root, "0.9.0")
            filtered_lines = [
                line
                for line in sums_text.splitlines()
                if "starter-0.9.0-darwin-arm64.tar.gz" not in line
            ]
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            sums_file.write_text("\n".join(filtered_lines) + "\n", encoding="utf-8")

            with self.assertRaises(ValueError):
                sync_release_checksums.sync_release_checksums(
                    copy_root,
                    tag="v0.9.0",
                    checksums_path=sums_file,
                    repo="acme/apps",
                )

            for rel, original in before_bytes.items():
                self.assertEqual(
                    (copy_root / rel).read_bytes(),
                    original,
                    f"{rel} must remain unchanged when sync fails",
                )

    def test_cli_main_returns_zero_on_success_and_nonzero_on_error(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            copy_root = Path(tmp) / "repo"
            shutil.copytree(REPO_ROOT / "apps", copy_root / "apps")
            shutil.copytree(REPO_ROOT / "presets", copy_root / "presets")

            sums_text, _expected = _build_full_checksums(copy_root, "0.9.1")
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            sums_file.write_text(sums_text, encoding="utf-8")

            rc_ok = sync_release_checksums.main(
                [
                    "--tag",
                    "v0.9.1",
                    "--checksums",
                    str(sums_file),
                    "--repo",
                    "acme/apps",
                    "--root",
                    str(copy_root),
                ]
            )
            self.assertEqual(rc_ok, 0)
            ok, msg = build_index.check_index(copy_root, repo="acme/apps")
            self.assertTrue(ok, msg)

            rc_missing = sync_release_checksums.main(
                [
                    "--tag",
                    "v0.9.1",
                    "--checksums",
                    str(Path(tmp) / "missing.txt"),
                    "--root",
                    str(copy_root),
                ]
            )
            self.assertNotEqual(rc_missing, 0)

            rc_bad_tag = sync_release_checksums.main(
                [
                    "--tag",
                    "not-a-version",
                    "--checksums",
                    str(sums_file),
                    "--root",
                    str(copy_root),
                ]
            )
            self.assertNotEqual(rc_bad_tag, 0)

    def test_release_workflow_stores_release_assets_in_runner_temp(self) -> None:
        workflow_path = REPO_ROOT / ".github" / "workflows" / "release.yml"
        workflow = workflow_path.read_text(encoding="utf-8")
        self.assertIn("\n  publish:\n", workflow)
        publish_section = workflow.split("\n  publish:\n", 1)[1]

        runner_assets = "${{ runner.temp }}/release-assets"
        self.assertIn(f"path: {runner_assets}", publish_section)
        self.assertRegex(
            publish_section,
            r'cd\s+"?\$\{\{\s*runner\.temp\s*\}\}/release-assets"?',
        )
        self.assertIn(f"{runner_assets}/*.zip", publish_section)
        self.assertIn(f"{runner_assets}/*.tar.gz", publish_section)
        self.assertIn(f"{runner_assets}/SHA256SUMS.txt", publish_section)
        self.assertRegex(
            publish_section,
            r'sync_release_checksums\.py\s+--tag\s+"\$\{TAG\}"\s+--checksums\s+"?\$\{\{\s*runner\.temp\s*\}\}/release-assets/SHA256SUMS\.txt"?',
        )

        matches = list(re.finditer(r"release-assets", publish_section))
        self.assertGreaterEqual(len(matches), 6)
        prefix = "${{ runner.temp }}/"
        for match in matches:
            start = match.start()
            self.assertEqual(
                publish_section[max(0, start - len(prefix)) : start],
                prefix,
                "Every release-assets path in publish must live under ${{ runner.temp }}/",
            )

    def _copy_repo_with_versions(self, root: Path, versions: dict[str, str]) -> None:
        shutil.copytree(REPO_ROOT / "apps", root / "apps")
        shutil.copytree(REPO_ROOT / "presets", root / "presets")
        for app_name, version in versions.items():
            app_json = root / "apps" / app_name / "app.json"
            manifest = json.loads(app_json.read_text(encoding="utf-8"))
            manifest["version"] = version
            app_json.write_bytes((json.dumps(manifest, indent=2) + "\n").encode("utf-8"))

    def _checksums_for_apps(
        self, root: Path, versions: dict[str, str]
    ) -> tuple[str, dict[tuple[str, str], tuple[str, str]]]:
        lines: list[str] = []
        expected: dict[tuple[str, str], tuple[str, str]] = {}
        for app_json in sorted((root / "apps").glob("*/app.json")):
            app_name = app_json.parent.name
            manifest = json.loads(app_json.read_text(encoding="utf-8"))
            version = versions.get(app_name, manifest["version"])
            for plat in sorted(manifest.get("artifacts", {})):
                ext = "zip" if plat.startswith("windows") else "tar.gz"
                filename = f"{app_name}-{version}-{plat}.{ext}"
                digest = hashlib.sha256(f"{app_name}:{version}:{plat}".encode("utf-8")).hexdigest()
                expected[(app_name, plat)] = (filename, digest)
                lines.append(f"{digest}  {filename}")
        return "\n".join(lines) + "\n", expected

    def test_sync_preserve_app_versions_keeps_manifest_versions_and_uses_tag_url(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            overrides = {"starter": "1.2.3", "diff-budget": "2.0.1"}
            self._copy_repo_with_versions(root, overrides)
            expected_versions = {
                p.parent.name: json.loads(p.read_text(encoding="utf-8"))["version"]
                for p in sorted((root / "apps").glob("*/app.json"))
            }

            sums_text, expected = self._checksums_for_apps(root, expected_versions)
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            sums_file.write_text(sums_text, encoding="utf-8")

            sync_release_checksums.sync_release_checksums(
                root,
                tag="v9.9.9",
                checksums_path=sums_file,
                repo="acme/apps",
                preserve_app_versions=True,
            )

            for app_name, expected_ver in expected_versions.items():
                manifest = json.loads(
                    (root / "apps" / app_name / "app.json").read_text(encoding="utf-8")
                )
                self.assertEqual(manifest["version"], expected_ver)
                for plat, art in manifest.get("artifacts", {}).items():
                    filename, digest = expected[(app_name, plat)]
                    self.assertEqual(
                        art["url"],
                        f"https://github.com/acme/apps/releases/download/v9.9.9/{filename}",
                    )
                    self.assertEqual(art["sha256"], digest)

            ok, msg = build_index.check_index(root, repo="acme/apps")
            self.assertTrue(ok, msg)
            index = json.loads((root / "index.json").read_text(encoding="utf-8"))
            self.assertEqual(index["apps"]["starter"]["version"], "1.2.3")
            self.assertEqual(index["apps"]["diff-budget"]["version"], "2.0.1")

    def test_sync_preserve_app_versions_rejects_mismatch_without_partial_writes(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            self._copy_repo_with_versions(root, {"starter": "1.2.3", "diff-budget": "2.0.1"})
            before = {
                p.relative_to(root): p.read_bytes()
                for p in sorted((root / "apps").glob("*/app.json"))
            }

            sums_text, _expected = self._checksums_for_apps(
                root, {"starter": "1.2.3", "diff-budget": "9.9.9"}
            )
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            sums_file.write_text(sums_text, encoding="utf-8")

            with self.assertRaises(ValueError):
                sync_release_checksums.sync_release_checksums(
                    root,
                    tag="v9.9.9",
                    checksums_path=sums_file,
                    repo="acme/apps",
                    preserve_app_versions=True,
                )

            for rel, original in before.items():
                self.assertEqual(
                    (root / rel).read_bytes(),
                    original,
                    f"{rel} must remain unchanged on version mismatch",
                )

    def test_cli_preserve_app_versions_flag(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            self._copy_repo_with_versions(root, {"starter": "1.2.3"})
            github_before = (root / "apps" / "github" / "app.json").read_bytes()

            starter_manifest = json.loads(
                (root / "apps" / "starter" / "app.json").read_text(encoding="utf-8")
            )
            lines: list[str] = []
            expected: dict[str, tuple[str, str]] = {}
            for plat in sorted(starter_manifest["artifacts"]):
                ext = "zip" if plat.startswith("windows") else "tar.gz"
                filename = f"starter-1.2.3-{plat}.{ext}"
                digest = hashlib.sha256(f"starter:1.2.3:{plat}".encode("utf-8")).hexdigest()
                expected[plat] = (filename, digest)
                lines.append(f"{digest}  {filename}")
            sums_file = Path(tmp) / "SHA256SUMS.txt"
            sums_file.write_text("\n".join(lines) + "\n", encoding="utf-8")

            rc = sync_release_checksums.main(
                [
                    "--tag",
                    "v9.9.9",
                    "--checksums",
                    str(sums_file),
                    "--repo",
                    "acme/apps",
                    "--root",
                    str(root),
                    "--incremental",
                    "--preserve-app-versions",
                ]
            )
            self.assertEqual(rc, 0)
            self.assertEqual((root / "apps" / "github" / "app.json").read_bytes(), github_before)
            starter_after = json.loads(
                (root / "apps" / "starter" / "app.json").read_text(encoding="utf-8")
            )
            self.assertEqual(starter_after["version"], "1.2.3")
            filename, digest = expected["linux-amd64"]
            self.assertEqual(
                starter_after["artifacts"]["linux-amd64"]["url"],
                f"https://github.com/acme/apps/releases/download/v9.9.9/{filename}",
            )
            self.assertEqual(starter_after["artifacts"]["linux-amd64"]["sha256"], digest)


if __name__ == "__main__":
    unittest.main()
