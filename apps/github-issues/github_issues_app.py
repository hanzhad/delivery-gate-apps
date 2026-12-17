"""GitHub Issues TrackerPort app (api_version: 1)."""

from __future__ import annotations

import inspect
import json
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

REPO_ISSUE_RE = re.compile(r"(?<![\w.-])([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)\b")
BARE_ISSUE_RE = re.compile(r"(?<![\w/&#.-])#(\d+)(?![\w-])")


@dataclass(frozen=True)
class ExecResult:
    exit_code: int
    stdout: str
    stderr: str


Runner = Callable[..., ExecResult]


class TrackerError(RuntimeError):
    pass


def run_cmd(cmd: Sequence[str], input_text: str | None = None) -> ExecResult:
    proc = subprocess.run(
        list(cmd),
        input=input_text,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )
    return ExecResult(proc.returncode, proc.stdout, proc.stderr)


def _invoke_runner(
    runner: Runner, cmd: Sequence[str], inp: str | None = None
) -> ExecResult:
    if inp is None:
        return runner(cmd)
    params = inspect.signature(runner).parameters
    if "input_text" in params or any(
        p.kind == inspect.Parameter.VAR_KEYWORD for p in params.values()
    ):
        return runner(cmd, input_text=inp)
    return runner(cmd, inp)


def gh_api(
    runner: Runner,
    endpoint: str,
    *,
    paginate: bool = False,
    method: str = "GET",
    payload: Any = None,
) -> Any:
    has_payload = payload is not None
    cmd = (
        ["gh", "api"]
        + (["--paginate", "--slurp"] if paginate else [])
        + (["-X", method] if method != "GET" else [])
        + (["--input", "-"] if has_payload else [])
        + [endpoint]
    )
    res = _invoke_runner(runner, cmd, json.dumps(payload) if has_payload else None)
    if res.exit_code:
        raise TrackerError((res.stderr or res.stdout).strip() or str(res.exit_code))
    return json.loads(res.stdout) if res.stdout.strip() else None


def gh_list(runner: Runner, endpoint: str, key: str | None = None) -> list[Any]:
    if "per_page=" not in endpoint:
        endpoint += ("&" if "?" in endpoint else "?") + "per_page=100"
    data = gh_api(runner, endpoint, paginate=True)
    if isinstance(data, dict):
        return list(data.get(key, [])) if key else [data]
    if not isinstance(data, list):
        return []
    if key:
        return [
            item
            for page in data
            if isinstance(page, dict)
            for item in (page[key] or () if key in page else [page])
        ]
    if data and all(isinstance(page, list) for page in data):
        return [item for page in data for item in page]
    return list(data)


def _tracker_hit(
    issue: Mapping[str, Any], field: str, marker: str, *required: str, par: bool = False
) -> bool:
    lines = {line.strip() for line in str(issue.get(field) or "").splitlines()}
    if marker in lines:
        return True
    prefixes = ("<!-- ", "Part of ") if par else ("<!-- ",)
    return not any(line.startswith(prefixes) for line in lines) and all(
        req in lines for req in required
    )


class GitHubIssuesApp(StdioApp):
    name = "github-issues"
    version = "0.1.0"
    provides = ("tracker",)

    def __init__(self, *, runner: Runner | None = None) -> None:
        super().__init__()
        self._runner: Runner = runner or run_cmd
        self._repos: tuple[str, ...] = ()
        self._default_repo = ""

        self.register("tracker.extract_refs", self.extract_refs)
        self.register("tracker.validate_open", self.validate_open)
        self.register("tracker.ensure_plan_tickets", self.ensure_plan_tickets)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        self._default_repo = str(self.config.get("repo") or "")
        opts = self.config.get("options")
        opts_map = opts if isinstance(opts, Mapping) else {}
        raw_repos = opts_map.get("repos")
        if isinstance(raw_repos, Sequence) and not isinstance(raw_repos, (str, bytes)):
            self._repos = tuple(str(r) for r in raw_repos if str(r).strip())
        elif self._default_repo:
            self._repos = (self._default_repo,)
        else:
            self._repos = ()

    def _effective_repos(self, params: Mapping[str, Any]) -> tuple[str, ...]:
        opts = params.get("options")
        if (
            isinstance(opts, Mapping)
            and isinstance(opts.get("repos"), Sequence)
            and not isinstance(opts.get("repos"), (str, bytes))
        ):
            return tuple(str(r) for r in opts["repos"] if str(r).strip())
        return self._repos

    def extract_refs(self, params: dict[str, Any]) -> dict[str, Any]:
        text = str(params.get("text") or "")
        repos = self._effective_repos(params)
        seen: set[str] = set()
        out: list[dict[str, str]] = []
        allow_all = "*" in repos
        allowed = {r.lower() for r in repos}
        default_repo = next(
            (r for r in repos if r != "*"),
            self._default_repo if allow_all else "",
        )

        def add(key: str, raw: str) -> None:
            seen.add(key)
            out.append({"tracker_kind": "github-issues", "key": key, "raw": raw})

        for match in REPO_ISSUE_RE.finditer(text):
            if allow_all or match.group(1).lower() in allowed:
                key = f"{match.group(1)}#{match.group(2)}"
                if key not in seen:
                    add(key, match.group(0))
        if default_repo:
            for match in BARE_ISSUE_RE.finditer(text):
                key = f"{default_repo}#{match.group(1)}"
                if key not in seen:
                    add(key, match.group(0))
        return {"refs": out}

    def validate_open(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_ref = params.get("ref")
        key = (
            str(raw_ref.get("key") or "")
            if isinstance(raw_ref, Mapping)
            else str(params.get("key") or "")
        )
        if "#" not in key:
            return {"valid": False, "state": "invalid", "error": "missing #"}
        repo, num = key.split("#", 1)
        if not repo:
            repos = self._effective_repos(params)
            repo = next((r for r in repos if r != "*"), self._default_repo)
        if not repo or "/" not in repo or not num.isdigit():
            return {"valid": False, "state": "invalid", "error": "invalid issue key"}
        try:
            data = gh_api(self._runner, f"repos/{repo}/issues/{num}") or {}
            state = str(data.get("state") or "")
            ok = state.upper() == "OPEN" and "pull_request" not in data
            return {
                "valid": ok,
                "state": state.lower(),
                "error": None if ok else "closed/pr",
            }
        except (TrackerError, RuntimeError, ValueError) as exc:
            return {"valid": False, "state": "error", "error": str(exc)}

    def ensure_plan_tickets(self, params: dict[str, Any]) -> dict[str, Any]:
        plan = params.get("plan")
        if not isinstance(plan, Sequence) or not plan:
            raise ValueError("empty plan")
        repos = self._effective_repos(params)
        repo = next((r for r in repos if r != "*"), self._default_repo)
        if not repo:
            raise ValueError("repos[0] required")
        sb = str(params["staging_branch"])
        ep = f"repos/{repo}/issues"
        pm = f"<!-- plan:{sb} -->"
        post = lambda title, body: gh_api(
            self._runner, ep, method="POST", payload={"title": title, "body": body}
        )
        issues = [
            item
            for item in gh_list(self._runner, f"{ep}?state=open")
            if isinstance(item, Mapping) and "pull_request" not in item
        ]
        parent = next(
            (i for i in issues if _tracker_hit(i, "body", pm, sb, par=True)), None
        ) or post(f"[{sb}] Plan", f"{pm}\n{sb}")
        pnum = int(parent["number"])
        pid = f"#{pnum}"
        if len(plan) == 1:
            return {
                "parent_id": pid,
                "slice_tickets": {str(plan[0]["task_id"]): pid},
                "mode": "checklist",
            }
        if len(plan) <= 3:
            body_lines = [
                f"- [ ] {t['task_id']}: {t['title']} (Part of {pid})" for t in plan
            ]
            gh_api(
                self._runner,
                f"{ep}/{pnum}",
                method="PATCH",
                payload={"body": f"{pm}\n{sb}\n" + "\n".join(body_lines)},
            )
            return {
                "parent_id": pid,
                "slice_tickets": {str(t["task_id"]): pid for t in plan},
                "mode": "checklist",
            }
        slice_tickets: dict[str, str] = {}
        for task in plan:
            tid = str(task["task_id"])
            cm = f"<!-- task:{pid}:{tid} -->"
            child = next(
                (i for i in issues if _tracker_hit(i, "body", cm, f"Part of {pid}", tid)),
                None,
            )
            if not child:
                deps_list = task.get("depends_on") or ()
                deps = f"\nBlocked by: {','.join(deps_list)}" if deps_list else ""
                child = post(
                    f"[{tid}] {task['title']}",
                    f"{cm}\nPart of {pid}\n{tid}\n{task.get('branch', '')}{deps}",
                )
            slice_tickets[tid] = f"#{child['number']}"
        return {
            "parent_id": pid,
            "slice_tickets": slice_tickets,
            "mode": "sub_issues",
        }


def main(argv: list[str] | None = None) -> int:
    return run_cli(GitHubIssuesApp, "delivery-gate github-issues tracker app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
