#!/usr/bin/env python3
"""Build cross-platform Nuitka --standalone release archives for delivery-gate-apps."""

from __future__ import annotations

import argparse
import hashlib
import os
import platform
import shutil
import subprocess
import sys
import tarfile
import tempfile
import zipfile
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]

APP_SPECS: dict[str, dict[str, object]] = {
    "starter": {"entry": "apps/starter/starter.py", "extra_bins": [], "copy_dirs": []},
    "local-worktree": {"entry": "apps/local-worktree/local_worktree.py", "extra_bins": [], "copy_dirs": []},
    "github": {"entry": "apps/github/github_app.py", "extra_bins": [], "copy_dirs": []},
    "github-issues": {"entry": "apps/github-issues/github_issues_app.py", "extra_bins": [], "copy_dirs": []},
    "linear": {"entry": "apps/linear/linear_app.py", "extra_bins": [], "copy_dirs": []},
    "self-review": {"entry": "apps/self-review/self_review.py", "extra_bins": [], "copy_dirs": []},
    "agent-devcontainers-orchestrator": {"entry": "apps/agent-devcontainers-orchestrator/agent_devcontainers_orchestrator.py", "extra_bins": [], "copy_dirs": []},
    "auto-review": {"entry": "apps/auto-review/auto_review.py", "extra_bins": [], "copy_dirs": []},
    "check-run": {"entry": "apps/check-run/check_run.py", "extra_bins": [], "copy_dirs": []},
    "diff-budget": {"entry": "apps/diff-budget/diff_budget_app.py", "extra_bins": [], "copy_dirs": []},
    "pr-policy": {"entry": "apps/pr-policy/pr_policy_app.py", "extra_bins": [], "copy_dirs": []},
    "human-approval": {"entry": "apps/human-approval/human_approval.py", "extra_bins": [], "copy_dirs": []},
    "executors": {"entry": "apps/executors/executors_app.py", "extra_bins": [], "copy_dirs": []},
    "task-spec": {"entry": "apps/task-spec/task_spec_app.py", "extra_bins": [], "copy_dirs": []},
    "test-writer": {"entry": "apps/test-writer/test_writer.py", "extra_bins": [], "copy_dirs": []},
    "pr-auto-assign": {"entry": "apps/pr-auto-assign/pr_auto_assign.py", "extra_bins": [], "copy_dirs": []},
    "antigravity": {
        "entry": "apps/antigravity/antigravity_app.py",
        "extra_bins": [("guard", "apps/antigravity/guard.py")],
        "copy_dirs": ["apps/antigravity/bundle"],
    },
    "claude-code": {"entry": "apps/claude-code/claude_code_app.py", "extra_bins": [], "copy_dirs": []},
    "cursor": {"entry": "apps/cursor/cursor_app.py", "extra_bins": [], "copy_dirs": []},
}
DOC_FILES = ("AGENTS.md", "SKILL.md")


def detect_platform() -> str:
    sys_name = platform.system().lower()
    machine = platform.machine().lower()
    if sys_name == "windows":
        return "windows-amd64"
    if sys_name == "linux":
        return "linux-amd64"
    if sys_name == "darwin":
        if machine not in ("arm64", "aarch64"):
            raise RuntimeError(f"expected arm64 macOS runner, got {machine!r}")
        return "darwin-arm64"
    raise RuntimeError(f"unsupported platform: {sys_name}/{machine}")


def _exe_name(stem: str, plat: str) -> str:
    return f"{stem}.exe" if plat.startswith("windows") else stem


def _run_nuitka(entry: Path, output_name: str, out_dir: Path, plat: str) -> Path:
    exe = _exe_name(output_name, plat)
    cmd = [
        sys.executable,
        "-m",
        "nuitka",
        "--standalone",
        "--assume-yes-for-downloads",
        "--remove-output",
        f"--output-dir={out_dir}",
        f"--output-filename={exe}",
        "--include-package=shared",
        str(entry),
    ]
    env = dict(os.environ)
    existing_pp = env.get("PYTHONPATH", "")
    env["PYTHONPATH"] = (
        f"{REPO_ROOT}{os.pathsep}{existing_pp}" if existing_pp else str(REPO_ROOT)
    )
    proc = subprocess.run(cmd, cwd=str(REPO_ROOT), env=env, check=False)
    if proc.returncode != 0:
        raise RuntimeError(f"nuitka failed for {entry} (exit {proc.returncode})")
    dist_name = f"{entry.stem}.dist"
    dist_dir = out_dir / dist_name
    if not dist_dir.is_dir():
        candidates = [p for p in out_dir.glob("*.dist") if p.is_dir()]
        if not candidates:
            raise FileNotFoundError(f"missing .dist directory in {out_dir}")
        dist_dir = candidates[0]
    return dist_dir


def _merge_tree(src: Path, dst: Path) -> None:
    for item in src.rglob("*"):
        if item.is_symlink():
            raise RuntimeError(f"refusing symlink in build output: {item}")
        rel = item.relative_to(src)
        target = dst / rel
        if item.is_dir():
            target.mkdir(parents=True, exist_ok=True)
        else:
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(item, target)


def _package_archive(stage_dir: Path, archive_path: Path, plat: str) -> str:
    archive_path.parent.mkdir(parents=True, exist_ok=True)
    if plat.startswith("windows"):
        with zipfile.ZipFile(archive_path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
            for item in sorted(stage_dir.rglob("*")):
                if item.is_file():
                    zf.write(item, item.relative_to(stage_dir).as_posix())
    else:
        with tarfile.open(archive_path, "w:gz") as tf:
            for item in sorted(stage_dir.rglob("*")):
                rel = item.relative_to(stage_dir).as_posix()
                tf.add(item, arcname=rel, recursive=False)
    return hashlib.sha256(archive_path.read_bytes()).hexdigest()


def stage_app_metadata(app_dir: Path, dist_dir: Path) -> list[str]:
    """Copy app.json and optional AGENTS.md / SKILL.md into dist_dir."""
    copied: list[str] = []
    shutil.copy2(app_dir / "app.json", dist_dir / "app.json")
    copied.append("app.json")
    for doc_name in DOC_FILES:
        src_doc = app_dir / doc_name
        if src_doc.is_symlink():
            raise RuntimeError(f"refusing symlink in build input: {src_doc}")
        if src_doc.is_file():
            shutil.copy2(src_doc, dist_dir / doc_name)
            copied.append(doc_name)
    return copied


def collect_files_sha256(dist_dir: Path) -> dict[str, str]:
    """Return deterministic {rel_posix: sha256} map for all files in dist_dir."""
    files: dict[str, str] = {}
    for item in sorted(dist_dir.rglob("*")):
        if item.is_symlink():
            raise RuntimeError(f"refusing symlink in build output: {item}")
        if item.is_file():
            rel = item.relative_to(dist_dir).as_posix()
            files[rel] = hashlib.sha256(item.read_bytes()).hexdigest()
    return files


def build_app(name: str, version: str, plat: str, out_dir: Path) -> tuple[Path, str]:
    spec = APP_SPECS[name]
    entry = REPO_ROOT / str(spec["entry"])
    with tempfile.TemporaryDirectory(prefix=f"dg-nuitka-{name}-") as tmp:
        tmp_path = Path(tmp)
        main_out = tmp_path / "main"
        dist_dir = _run_nuitka(entry, name, main_out, plat)

        for extra_name, extra_rel in spec["extra_bins"]:  # type: ignore[attr-defined]
            extra_out = tmp_path / f"extra-{extra_name}"
            extra_dist = _run_nuitka(REPO_ROOT / extra_rel, extra_name, extra_out, plat)
            _merge_tree(extra_dist, dist_dir)

        stage_app_metadata(REPO_ROOT / "apps" / name, dist_dir)
        for copy_rel in spec["copy_dirs"]:  # type: ignore[attr-defined]
            src_dir = REPO_ROOT / copy_rel
            _merge_tree(src_dir, dist_dir / src_dir.name)
        collect_files_sha256(dist_dir)

        ext = "zip" if plat.startswith("windows") else "tar.gz"
        archive_path = out_dir / f"{name}-{version}-{plat}.{ext}"
        digest = _package_archive(dist_dir, archive_path, plat)
        return archive_path, digest


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="Release version (without leading v).")
    parser.add_argument("--platform", default="", help="Override platform (windows-amd64, linux-amd64, darwin-arm64).")
    parser.add_argument("--out-dir", default="dist", help="Output directory for archives and SHA256SUMS.txt.")
    parser.add_argument("--apps", nargs="*", default=list(APP_SPECS), help="Apps to build.")
    args = parser.parse_args(argv)

    version = args.version.lstrip("v")
    plat = args.platform or detect_platform()
    out_dir = (REPO_ROOT / args.out_dir).resolve() if not Path(args.out_dir).is_absolute() else Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    sums: list[str] = []
    for name in args.apps:
        if name not in APP_SPECS:
            raise SystemExit(f"unknown app: {name}")
        archive_path, digest = build_app(name, version, plat, out_dir)
        sums.append(f"{digest}  {archive_path.name}")
        print(f"built {archive_path.name}: {digest}")

    sums_file = out_dir / f"SHA256SUMS-{plat}.txt"
    sums_file.write_text("\n".join(sums) + "\n", encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
