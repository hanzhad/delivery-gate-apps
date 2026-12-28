#!/usr/bin/env python3
"""Plan incremental releases, cross-compile Go apps, and merge index metadata."""

from __future__ import annotations

import argparse
import copy
import hashlib
import json
import os
import shutil
import subprocess
import tarfile
import tempfile
import zipfile
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence

REPO_ROOT = Path(__file__).resolve().parents[1]
DOC_FILES = ("AGENTS.md", "SKILL.md", "README.md")
GO_PLATFORMS: tuple[tuple[str, str, str], ...] = (
    ("linux-amd64", "linux", "amd64"),
    ("windows-amd64", "windows", "amd64"),
    ("darwin-arm64", "darwin", "arm64"),
)
GoRunner = Callable[[list[str], Path, dict[str, str]], None]


def detect_app_runtime(app_dir: Path) -> str:
    """Return 'go', 'declarative', or 'python' for an app directory."""
    if (app_dir / "main.go").is_file():
        return "go"
    cmd_dir = app_dir / "cmd"
    if cmd_dir.is_dir() and any(cmd_dir.rglob("*.go")):
        return "go"
    app_json = app_dir / "app.json"
    if app_json.is_file():
        manifest = json.loads(app_json.read_text(encoding="utf-8"))
        kind = manifest.get("kind")
        provides = manifest.get("provides")
        has_exec = bool(manifest.get("command") or manifest.get("entrypoint"))
        guard = manifest.get("guard")
        has_ask_rules = isinstance(guard, Mapping) and isinstance(guard.get("ask_rules"), list)
        has_barriers = (
            isinstance(guard, Mapping)
            and isinstance(guard.get("barriers"), list)
            and len(guard["barriers"]) > 0
        )
        if not has_exec and (
            kind == "skill"
            or provides == ["skill"]
            or (kind == "guard" and provides == ["guard"] and (has_ask_rules or has_barriers))
        ):
            return "declarative"
    return "python"


def discover_apps(root: Path) -> dict[str, str]:
    """Discover all apps under apps/*/app.json and map each name to its runtime."""
    apps_dir = root / "apps"
    return {
        app_json.parent.name: detect_app_runtime(app_json.parent)
        for app_json in sorted(apps_dir.glob("*/app.json"))
    }


def plan_release(
    root: Path,
    changed_files: Sequence[str],
    *,
    force_all: bool = False,
) -> dict[str, Any]:
    """Compute changed Go and Python apps from changed repository paths."""
    discovered = discover_apps(root)
    if force_all:
        selected = set(discovered)
    else:
        selected = set()
        for raw_path in changed_files:
            rel = raw_path.strip().replace("\\", "/").lstrip("./")
            if not rel:
                continue
            if rel in ("go.mod", "go.sum"):
                selected.update(name for name, rt in discovered.items() if rt == "go")
            elif rel.startswith("apps/"):
                parts = rel.split("/")
                if len(parts) >= 2 and parts[1] in discovered:
                    selected.add(parts[1])

    go_apps = sorted(name for name in selected if discovered[name] == "go")
    python_apps = sorted(name for name in selected if discovered[name] == "python")
    changed_apps = sorted(selected)
    return {
        "go_apps": go_apps,
        "python_apps": python_apps,
        "changed_apps": changed_apps,
        "has_go": bool(go_apps),
        "has_python": bool(python_apps),
        "has_changes": bool(changed_apps),
    }


def merge_index(
    previous_index: Mapping[str, Any],
    updated_apps: Mapping[str, Mapping[str, Any]],
) -> dict[str, Any]:
    """Merge updated app entries into previous index.json without altering unchanged apps."""
    merged = copy.deepcopy(dict(previous_index))
    apps = dict(merged.get("apps") or {})
    for app_name, entry in updated_apps.items():
        apps[app_name] = copy.deepcopy(dict(entry))
    merged["apps"] = dict(sorted(apps.items()))
    return merged


def go_build_targets(app_dir: Path, app_name: str) -> list[tuple[str, str]]:
    """Return sorted (binary_stem, go_package) targets for a Go app directory."""
    targets: list[tuple[str, str]] = []
    if (app_dir / "main.go").is_file():
        targets.append((app_name, f"./apps/{app_name}"))
    cmd_dir = app_dir / "cmd"
    if cmd_dir.is_dir():
        for subdir in sorted(p for p in cmd_dir.iterdir() if p.is_dir()):
            if any(subdir.glob("*.go")):
                targets.append((subdir.name, f"./apps/{app_name}/cmd/{subdir.name}"))
    if not targets:
        raise ValueError(f"No Go main package found in {app_dir}")
    return targets


def _copy_tree(src: Path, dst: Path) -> None:
    for item in src.rglob("*"):
        if item.is_symlink():
            raise RuntimeError(f"Refusing symlink in build input: {item}")
        target = dst / item.relative_to(src)
        if item.is_dir():
            target.mkdir(parents=True, exist_ok=True)
        else:
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(item, target)


def _copy_go_sources(app_dir: Path, dst_dir: Path, *, exclude_dir: Path | None = None) -> None:
    exclude_rel: Path | None = None
    if exclude_dir is not None:
        try:
            rel = exclude_dir.resolve().relative_to(app_dir.resolve())
        except ValueError:
            rel = None
        if rel is not None and rel != Path("."):
            exclude_rel = rel

    def _walk(current: Path) -> None:
        for item in sorted(current.iterdir()):
            if item.name.startswith("."):
                continue
            rel = item.relative_to(app_dir)
            if exclude_rel is not None and rel == exclude_rel:
                continue
            if item.is_symlink():
                if item.is_dir() or item.suffix == ".go":
                    raise RuntimeError(f"Refusing symlink in build input: {item}")
                continue
            if item.is_dir():
                _walk(item)
                continue
            if item.is_file() and item.suffix == ".go" and not item.name.endswith("_test.go"):
                target = dst_dir / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(item, target)

    _walk(app_dir)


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
                tf.add(item, arcname=item.relative_to(stage_dir).as_posix(), recursive=False)
    return hashlib.sha256(archive_path.read_bytes()).hexdigest()


def _default_go_runner(cmd: list[str], cwd: Path, env: dict[str, str]) -> None:
    subprocess.run(cmd, cwd=str(cwd), env=env, check=True)


def build_go_app(
    root: Path,
    app_name: str,
    version: str,
    out_dir: Path,
    *,
    runner: GoRunner | None = None,
) -> list[tuple[Path, str]]:
    """Cross-compile one Go app for all release platforms with CGO_ENABLED=0."""
    clean_ver = version.lstrip("v")
    app_dir = root / "apps" / app_name
    manifest = json.loads((app_dir / "app.json").read_text(encoding="utf-8"))
    targets = go_build_targets(app_dir, app_name)
    exec_runner = runner or _default_go_runner
    out_dir.mkdir(parents=True, exist_ok=True)

    harness = manifest.get("harness")
    bundle_rel = harness.get("bundle_dir") if isinstance(harness, dict) else None
    results: list[tuple[Path, str]] = []

    for plat, goos, goarch in GO_PLATFORMS:
        with tempfile.TemporaryDirectory(prefix=f"dg-go-{app_name}-{plat}-") as tmp:
            stage_dir = Path(tmp)
            env = dict(os.environ)
            env["CGO_ENABLED"] = "0"
            env["GOOS"] = goos
            env["GOARCH"] = goarch
            for bin_stem, pkg in targets:
                exe = f"{bin_stem}.exe" if goos == "windows" else bin_stem
                cmd = ["go", "build", "-trimpath", "-ldflags=-s -w", "-o", str(stage_dir / exe), pkg]
                exec_runner(cmd, root, env)

            shutil.copy2(app_dir / "app.json", stage_dir / "app.json")
            for doc_name in DOC_FILES:
                doc_path = app_dir / doc_name
                if doc_path.is_symlink():
                    raise RuntimeError(f"Refusing symlink in build input: {doc_path}")
                if doc_path.is_file():
                    shutil.copy2(doc_path, stage_dir / doc_name)
            bundle_dir: Path | None = None
            if isinstance(bundle_rel, str) and bundle_rel:
                bundle_dir = app_dir / bundle_rel
                if bundle_dir.is_dir():
                    _copy_tree(bundle_dir, stage_dir / bundle_dir.name)
            _copy_go_sources(app_dir, stage_dir / "src", exclude_dir=bundle_dir)

            ext = "zip" if goos == "windows" else "tar.gz"
            archive_path = out_dir / f"{app_name}-{clean_ver}-{plat}.{ext}"
            digest = _package_archive(stage_dir, archive_path, plat)
            results.append((archive_path, digest))
    return results


def find_previous_tag(root: Path, *, current_tag: str = "") -> str:
    """Return the latest merged v* tag before current_tag, or empty string."""
    proc = subprocess.run(
        ["git", "tag", "--merged", "HEAD", "--sort=-v:refname", "v*"],
        cwd=str(root),
        check=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    skip = current_tag.strip()
    for line in proc.stdout.splitlines():
        tag = line.strip()
        if tag and tag != skip:
            return tag
    return ""


def git_changed_files(root: Path, prev_tag: str, head_ref: str = "HEAD") -> list[str]:
    """Return repository-relative file paths changed between prev_tag and head_ref."""
    proc = subprocess.run(
        ["git", "diff", "--name-only", f"{prev_tag}..{head_ref}"],
        cwd=str(root),
        check=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    return [line.strip() for line in proc.stdout.splitlines() if line.strip()]


def _write_github_output(path: Path, values: Mapping[str, str]) -> None:
    lines = [f"{key}={val}\n" for key, val in values.items()]
    with path.open("a", encoding="utf-8", newline="\n") as handle:
        handle.writelines(lines)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    plan_cmd = sub.add_parser("plan", help="Compute incremental release plan.")
    plan_cmd.add_argument("--root", type=Path, default=REPO_ROOT)
    plan_cmd.add_argument("--tag", default="")
    plan_cmd.add_argument("--prev-tag", default="")
    plan_cmd.add_argument("--force-all", action="store_true")
    plan_cmd.add_argument("--github-output", type=Path, default=None)

    build_cmd = sub.add_parser("build-go", help="Cross-compile Go apps.")
    build_cmd.add_argument("--root", type=Path, default=REPO_ROOT)
    build_cmd.add_argument("--version", default="")
    build_cmd.add_argument("--use-manifest-version", action="store_true")
    build_cmd.add_argument("--out-dir", default="dist")
    build_cmd.add_argument("--apps", nargs="+", required=True)

    merge_cmd = sub.add_parser(
        "merge-index", help="Merge updated app metadata into previous index.json."
    )
    merge_cmd.add_argument("--previous", type=Path, required=True)
    merge_cmd.add_argument("--updated", type=Path, required=True)
    merge_cmd.add_argument("--out", type=Path, required=True)

    args = parser.parse_args(argv)
    if args.command == "plan":
        prev_tag = args.prev_tag or find_previous_tag(args.root, current_tag=args.tag)
        if args.force_all or not prev_tag:
            plan = plan_release(args.root, [], force_all=True)
        else:
            changed = git_changed_files(args.root, prev_tag, "HEAD")
            plan = plan_release(args.root, changed, force_all=False)
        plan["prev_tag"] = prev_tag
        if args.github_output is not None:
            _write_github_output(
                args.github_output,
                {
                    "prev_tag": prev_tag,
                    "go_apps": " ".join(plan["go_apps"]),
                    "python_apps": " ".join(plan["python_apps"]),
                    "has_go": "true" if plan["has_go"] else "false",
                    "has_python": "true" if plan["has_python"] else "false",
                    "has_changes": "true" if plan["has_changes"] else "false",
                },
            )
        print(json.dumps(plan, indent=2))
        return 0

    if args.command == "merge-index":
        previous = json.loads(args.previous.read_text(encoding="utf-8"))
        updated_doc = json.loads(args.updated.read_text(encoding="utf-8"))
        updated_apps = (
            updated_doc["apps"]
            if isinstance(updated_doc, dict) and isinstance(updated_doc.get("apps"), dict)
            else updated_doc
        )
        merged = merge_index(previous, updated_apps)
        args.out.write_bytes((json.dumps(merged, indent=2) + "\n").encode("utf-8"))
        return 0

    if not args.use_manifest_version and not args.version:
        parser.error("--version is required unless --use-manifest-version is set")

    out_dir = (
        (args.root / args.out_dir).resolve()
        if not Path(args.out_dir).is_absolute()
        else Path(args.out_dir)
    )
    sums: list[str] = []
    for app_name in args.apps:
        if args.use_manifest_version:
            manifest_path = args.root / "apps" / app_name / "app.json"
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
            raw_version = manifest.get("version")
            if not isinstance(raw_version, str) or not raw_version.strip():
                raise ValueError(f"{manifest_path}: missing or empty version")
            app_version = raw_version.strip()
        else:
            app_version = args.version
        for archive_path, digest in build_go_app(args.root, app_name, app_version, out_dir):
            sums.append(f"{digest}  {archive_path.name}")
            print(f"built {archive_path.name}: {digest}")
    (out_dir / "SHA256SUMS-go.txt").write_text("\n".join(sums) + "\n", encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
