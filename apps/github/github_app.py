"""GitHub ForgePort, GitHub Issues TrackerPort, and gh CLI guard app (api_version: 1)."""

from __future__ import annotations

import inspect
import json
import re
import subprocess
import sys
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence
from urllib.parse import quote as _url_quote

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, run_cli  # noqa: E402

API_MUT_RE = re.compile(r"/(?:reviews|statuses|check-runs)(?:$|[/?])")
REPO_ISSUE_RE = re.compile(r"(?<![\w.-])([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)\b")
BARE_ISSUE_RE = re.compile(r"(?<![\w/&#.-])#(\d+)(?![\w-])")
GH_GUARD_DEFAULTS: dict[str, str] = {
    "pr_create_slot": "allow",
    "pr_create": "ask",
    "pr_close": "ask",
    "pr_reopen": "ask",
    "pr_review": "ask",
    "pr_merge_admin": "deny",
}
_GH_GUARD_VERDICTS = frozenset(("allow", "ask", "deny"))


@dataclass(frozen=True)
class ExecResult:
    exit_code: int
    stdout: str
    stderr: str


Runner = Callable[..., ExecResult]


class ForgeError(RuntimeError):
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
        raise ForgeError((res.stderr or res.stdout).strip() or str(res.exit_code))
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


def _s(mapping: Any, key: str, default: str = "") -> str:
    return str((mapping or {}).get(key) or default)


def _is_404(msg: str) -> bool:
    low = msg.lower()
    return "404" in low or "not found" in low


def _patch_bytes(patch: str) -> int:
    if "@@ " not in patch:
        return 0
    return sum(
        len(line[1:].encode("utf-8"))
        for line in ("\n" + patch).split("\n@@ ", 1)[1].splitlines()
        if line.startswith("+")
    )


def _changed_file(item: Mapping[str, Any]) -> dict[str, Any]:
    patch = _s(item, "patch")
    return {
        "path": str(item["filename"]),
        "additions": int(item.get("additions") or 0),
        "deletions": int(item.get("deletions") or 0),
        "added_bytes": _patch_bytes(patch),
        "status": _s(item, "status", "modified"),
        "previous_path": item.get("previous_filename"),
        "patch": patch,
    }


def _mergeable(pr: Mapping[str, Any]) -> str:
    upper = _s(pr, "mergeable").upper()
    if upper in ("MERGEABLE", "CONFLICTING", "UNKNOWN"):
        return upper
    if pr.get("mergeable") is True:
        return "MERGEABLE"
    if pr.get("mergeable") is False or _s(pr, "mergeable_state").lower() == "dirty":
        return "CONFLICTING"
    return "UNKNOWN"


def _pr_snapshot(repo: str, pr: Mapping[str, Any], **extra: Any) -> dict[str, Any]:
    head = pr.get("head") or {}
    base = pr.get("base") or {}
    labels = [
        str(lbl["name"])
        for lbl in (pr.get("labels") or ())
        if isinstance(lbl, Mapping) and lbl.get("name")
    ]
    out: dict[str, Any] = {
        "repo": repo,
        "number": int(pr["number"]),
        "state": _s(pr, "state", "open").upper(),
        "is_draft": bool(pr.get("draft")),
        "mergeable": _mergeable(pr),
        "head_ref": _s(head, "ref"),
        "head_sha": _s(head, "sha"),
        "base_ref": _s(base, "ref"),
        "base_sha": _s(base, "sha"),
        "title": _s(pr, "title"),
        "body": _s(pr, "body"),
        "author": _s(pr.get("user"), "login"),
        "labels": labels,
        "files_status": "ok",
        "changed_files": [],
        "commits": [],
        "checks": [],
        "reviews": [],
        "comments": [],
        "review_decision": "",
    }
    out.update(extra)
    return out


def _resolve_gh_guard(raw: Any) -> dict[str, str]:
    out = dict(GH_GUARD_DEFAULTS)
    if raw is None:
        return out
    if not isinstance(raw, Mapping):
        raise ValueError("forge.gh_guard must be a mapping")
    for k, v in raw.items():
        if not isinstance(k, str) or k not in GH_GUARD_DEFAULTS:
            raise ValueError(f"unknown forge.gh_guard key: {k!r}")
        if not isinstance(v, str) or v not in _GH_GUARD_VERDICTS:
            raise ValueError(f"invalid forge.gh_guard verdict for {k!r}: {v!r}")
        out[k] = v
    return out


def _guard_decision(action: str, reason: str) -> dict[str, Any] | None:
    if action == "allow":
        return None
    return {
        "action": "ask" if action == "ask" else "deny",
        "reason": reason,
        "rewritten_command": None,
        "rewritten_args": None,
    }


def _eval_gh_guard(
    policy: Mapping[str, str], tool_name: str, tokens: Sequence[str]
) -> dict[str, Any] | None:
    if not tokens:
        return None
    exe = tokens[0].replace("\\", "/").rsplit("/", 1)[-1].lower()
    if exe.endswith(".exe"):
        exe = exe[:-4]
    if exe != "gh":
        return None
    args = list(tokens[1:])
    sub = args[0].lower() if args else ""
    act = args[1].lower() if len(args) > 1 else ""
    rest = args[1:]
    joined = " ".join(rest)
    deny = lambda reason="blocked": _guard_decision("deny", reason)

    if (sub, act) == ("repo", "delete"):
        return deny()
    if sub == "pr" and re.search(r"--add-label(?:=|\s+)\S*no-review", joined, re.I):
        return deny()
    if sub == "pr" and act == "create":
        tn = str(tool_name or "").strip()
        key = (
            "pr_create_slot"
            if (tn == "slot_exec" or (tn.startswith("mcp_") and tn.endswith("_slot_exec")))
            else "pr_create"
        )
        return _guard_decision(policy[key], f"gh pr create ({key})")
    if sub == "pr" and act in ("close", "reopen", "review"):
        return _guard_decision(policy[f"pr_{act}"], f"gh pr {act}")
    if (sub, act) == ("pr", "merge"):
        if re.search(r"(?:^|\s)--auto(?:=|\s|$)", joined, re.I):
            return deny()
        if re.search(r"(?:^|\s)--admin(?:=|\s|$)", joined, re.I):
            return _guard_decision(policy["pr_merge_admin"], "gh pr merge --admin")
        if re.search(
            r"(?:^|\s)--match-head-commit(?:=|\s+)[0-9a-fA-F]{40}(?:\s|$)", joined
        ):
            return _guard_decision("ask", "merge")
        return deny("missing --match-head-commit")
    if sub != "api":
        return None
    if re.search(
        r"(?:^|\s)graphql(?:\s|$)|(?:merge|close)PullRequest|enablePullRequestAutoMerge",
        joined,
        re.I,
    ) or any(re.search(r"/merge(?:$|\?)", a) for a in rest):
        return deny()
    has_input = bool(
        re.search(r"(?:^|\s)(?:-[fF]|--(?:raw-)?field|--input)(?:=|\s|$)", joined)
    )
    mr = re.search(r"(?:^|\s)(?:-X\s*|--method(?:=|\s+))([A-Za-z]+)", joined)
    methods = ("POST", "PUT", "PATCH", "DELETE")
    method = (
        mr.group(1).upper()
        if mr
        else next(
            (a.upper() for a in rest if a.upper() in methods),
            "POST" if has_input else "GET",
        )
    )
    if method in methods and any(API_MUT_RE.search(a) for a in rest):
        return deny()
    return None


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


class GitHubApp(StdioApp):
    name = "github"
    version = "0.1.0"
    provides = ("forge", "tracker", "guard")
    protected_path_globs = (".github/workflows/**",)

    def __init__(
        self,
        *,
        runner: Runner | None = None,
        sleep_fn: Callable[[float], None] = time.sleep,
    ) -> None:
        super().__init__()
        self._runner: Runner = runner or run_cmd
        self._sleep = sleep_fn
        self._actor: str | None = None
        self._gh_guard = dict(GH_GUARD_DEFAULTS)
        self._repos: tuple[str, ...] = ()
        self._default_repo = ""

        self.register("forge.fetch_pr_snapshot", self.fetch_pr_snapshot)
        self.register("forge.find_open_prs_by_head", self.find_open_prs_by_head)
        self.register("forge.compare_commits", self.compare_commits)
        self.register("forge.ensure_remote_branch", self.ensure_remote_branch)
        self.register("forge.create_pr", self.create_pr)
        self.register("forge.post_comment", self.post_comment)
        self.register("forge.current_actor", self.current_actor)
        self.register("forge.approve_pr", self.approve_pr)
        self.register("forge.squash_merge", self.squash_merge)

        self.register("tracker.extract_refs", self.extract_refs)
        self.register("tracker.validate_open", self.validate_open)
        self.register("tracker.ensure_plan_tickets", self.ensure_plan_tickets)

        self.register("guard.eval", self.guard_eval)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        self._default_repo = str(self.config.get("repo") or "")
        opts = self.config.get("options")
        opts_map = opts if isinstance(opts, Mapping) else {}
        protect_wf = bool(opts_map.get("protect_workflows", True))
        self.protected_path_globs = (".github/workflows/**",) if protect_wf else ()
        self._gh_guard = _resolve_gh_guard(opts_map.get("gh_guard"))
        raw_repos = opts_map.get("repos")
        if isinstance(raw_repos, Sequence) and not isinstance(raw_repos, (str, bytes)):
            self._repos = tuple(str(r) for r in raw_repos if str(r).strip())
        elif self._default_repo:
            self._repos = (self._default_repo,)
        else:
            self._repos = ()

    def _review_decision(self, repo: str, pr_number: int, pr: Mapping[str, Any]) -> str:
        for key in ("reviewDecision", "review_decision"):
            if key in pr:
                return _s(pr, key).strip().upper()
        try:
            res = _invoke_runner(
                self._runner,
                [
                    "gh",
                    "pr",
                    "view",
                    str(pr_number),
                    "--repo",
                    repo,
                    "--json",
                    "reviewDecision",
                ],
            )
            if res.exit_code != 0 or not res.stdout.strip():
                return "ERROR"
            data = json.loads(res.stdout)
            if not isinstance(data, Mapping) or "reviewDecision" not in data:
                return "ERROR"
            return _s(data, "reviewDecision").strip().upper()
        except Exception:  # noqa: BLE001
            return "ERROR"

    def _collect_checks(
        self, list_fn: Callable[..., list[Any]], sha: str
    ) -> list[dict[str, Any]]:
        if not sha:
            return []
        out: list[dict[str, Any]] = [
            {
                "name": _s(c, "name"),
                "status": _s(c, "status"),
                "conclusion": c.get("conclusion"),
                "steps": [],
                "is_commit_status": False,
            }
            for c in list_fn(f"commits/{sha}/check-runs", "check_runs")
        ]
        for run in list_fn(f"actions/runs?head_sha={sha}", "workflow_runs"):
            rid = run.get("id")
            if not rid:
                continue
            for job in list_fn(f"actions/runs/{rid}/jobs", "jobs"):
                steps = [
                    {
                        "name": _s(s, "name"),
                        "status": _s(s, "status"),
                        "conclusion": s.get("conclusion"),
                    }
                    for s in (job.get("steps") or ())
                ]
                cr = {
                    "name": _s(job, "name") or _s(run, "name"),
                    "status": _s(job, "status"),
                    "conclusion": job.get("conclusion"),
                    "steps": steps,
                    "is_commit_status": False,
                }
                idx = next(
                    (
                        i
                        for i, existing in enumerate(out)
                        if not existing["is_commit_status"]
                        and existing["name"] == cr["name"]
                        and not existing["steps"]
                    ),
                    None,
                )
                if idx is not None:
                    out[idx] = cr
                else:
                    out.append(cr)
        seen: set[str] = set()
        for st in list_fn(f"commits/{sha}/statuses"):
            ctx = _s(st, "context")
            if ctx in seen:
                continue
            seen.add(ctx)
            raw_state = _s(st, "state").lower()
            out.append(
                {
                    "name": ctx,
                    "status": "in_progress" if raw_state == "pending" else "completed",
                    "conclusion": (
                        None
                        if raw_state == "pending"
                        else ("success" if raw_state == "success" else "failure")
                    ),
                    "steps": [],
                    "is_commit_status": True,
                }
            )
        return out

    def fetch_pr_snapshot(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or self._default_repo)
        pr_number = int(params["pr_number"])
        base = f"pulls/{pr_number}"
        list_fn = lambda sub, key=None: gh_list(self._runner, f"repos/{repo}/{sub}", key)
        pr = gh_api(self._runner, f"repos/{repo}/{base}")
        sha = _s(pr.get("head"), "sha")
        try:
            files = [_changed_file(f) for f in list_fn(f"{base}/files")]
            files_status = "ok"
        except Exception:  # noqa: BLE001
            files, files_status = [], "error"
        commits = [
            {
                "sha": c["sha"],
                "message": _s(c.get("commit"), "message"),
                "parents": [
                    p["sha"] for p in (c.get("parents") or ()) if "sha" in p
                ],
            }
            for c in list_fn(f"{base}/commits")
        ]
        reviews = [
            {
                "author": _s(u := (rv.get("user") or {}), "login"),
                "state": _s(rv, "state").upper(),
                "commit_oid": _s(rv, "commit_id"),
                "is_bot": u.get("type") == "Bot" or _s(u, "login").endswith("[bot]"),
                "body": _s(rv, "body"),
                "submitted_at": _s(rv, "submitted_at") or _s(rv, "submittedAt"),
            }
            for rv in list_fn(f"{base}/reviews")
        ]
        comments = [
            {
                "id": _s(cm, "id"),
                "author": _s(cm.get("user"), "login"),
                "body": _s(cm, "body"),
                "created_at": _s(cm, "created_at"),
            }
            for cm in list_fn(f"issues/{pr_number}/comments")
        ]
        return _pr_snapshot(
            repo,
            pr,
            files_status=files_status,
            changed_files=files,
            commits=commits,
            checks=self._collect_checks(list_fn, sha),
            reviews=reviews,
            comments=comments,
            review_decision=self._review_decision(repo, pr_number, pr),
        )

    def find_open_prs_by_head(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or self._default_repo)
        head_ref = str(params["head_ref"])
        qh = head_ref if ":" in head_ref else f"{repo.split('/', 1)[0]}:{head_ref}"
        prs = gh_list(self._runner, f"repos/{repo}/pulls?state=open&head={_url_quote(qh)}")
        return {"prs": [_pr_snapshot(repo, p) for p in prs]}

    def compare_commits(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or self._default_repo)
        base_oid = str(params["base_oid"])
        head_oid = str(params["head_oid"])
        data = gh_api(self._runner, f"repos/{repo}/compare/{base_oid}...{head_oid}") or {}
        files = [_changed_file(f) for f in (data.get("files") or ())]
        return {"files": files, "changed_files": files}

    def ensure_remote_branch(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or self._default_repo)
        branch = str(params["branch"])
        from_ref = str(params["from_ref"])
        rp = f"repos/{repo}"
        head_fn = lambda ref: _invoke_runner(
            self._runner, ["gh", "api", f"{rp}/git/ref/heads/{_url_quote(ref)}"]
        )
        res = head_fn(branch)
        if res.exit_code == 0:
            return {"sha": str(json.loads(res.stdout)["object"]["sha"])}
        err_msg = (res.stderr or res.stdout).strip()
        if not _is_404(err_msg):
            raise ForgeError(err_msg or "branch lookup failed")
        from_res = head_fn(from_ref)
        if from_res.exit_code == 0:
            oid = str(json.loads(from_res.stdout)["object"]["sha"])
        else:
            oid = str(gh_api(self._runner, f"{rp}/commits/{_url_quote(from_ref)}")["sha"])
        gh_api(
            self._runner,
            f"{rp}/git/refs",
            method="POST",
            payload={"ref": f"refs/heads/{branch}", "sha": oid},
        )
        return {"sha": oid}

    def create_pr(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or self._default_repo)
        data = gh_api(
            self._runner,
            f"repos/{repo}/pulls",
            method="POST",
            payload={
                "title": str(params["title"]),
                "head": str(params["head"]),
                "base": str(params["base"]),
                "body": str(params.get("body") or ""),
            },
        )
        if not isinstance(data, Mapping) or not data.get("number"):
            raise ForgeError("missing pull request number")
        return {"number": int(data["number"])}

    def post_comment(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or self._default_repo)
        pr_number = int(params["pr_number"])
        gh_api(
            self._runner,
            f"repos/{repo}/issues/{pr_number}/comments",
            method="POST",
            payload={"body": str(params["body"])},
        )
        return {"ok": True}

    def current_actor(self, _params: dict[str, Any]) -> dict[str, Any]:
        if self._actor is not None:
            return {"actor": self._actor}
        try:
            res = _invoke_runner(self._runner, ["gh", "api", "user", "--jq", ".login"])
            if res.exit_code == 0 and res.stdout.strip():
                self._actor = res.stdout.strip()
                return {"actor": self._actor}
        except Exception:  # noqa: BLE001
            pass
        return {"actor": ""}

    def approve_pr(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or self._default_repo)
        pr_number = int(params["pr_number"])
        head_sha = str(params["head_sha"])
        body = str(params.get("body") or "")
        msg = body or f"delivery-gate: approved verified head {head_sha[:12]}"
        res = _invoke_runner(
            self._runner,
            [
                "gh",
                "api",
                f"repos/{repo}/pulls/{pr_number}/reviews",
                "-X",
                "POST",
                "-f",
                "event=APPROVE",
                "-f",
                f"commit_id={head_sha}",
                "-f",
                f"body={msg}",
            ],
        )
        if res.exit_code:
            raise ForgeError((res.stderr or res.stdout).strip() or str(res.exit_code))
        return {"ok": True}

    def squash_merge(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = str(params.get("repo") or self._default_repo)
        pr_number = int(params["pr_number"])
        expected_head_sha = str(params["expected_head_sha"])
        res = _invoke_runner(
            self._runner,
            [
                "gh",
                "pr",
                "merge",
                str(pr_number),
                "--repo",
                repo,
                "--squash",
                "--match-head-commit",
                expected_head_sha,
            ],
        )
        if res.exit_code == 0:
            match = re.search(r"\b([0-9a-fA-F]{40})\b", res.stdout)
            if match:
                return {
                    "merged": True,
                    "merge_commit_oid": match.group(1),
                    "drifted": False,
                    "error": None,
                }
            err = ""
            for idx in range(3):
                try:
                    oid = _s(
                        gh_api(self._runner, f"repos/{repo}/pulls/{pr_number}"),
                        "merge_commit_sha",
                    )
                    if re.fullmatch(r"[0-9a-fA-F]{40}", oid):
                        return {
                            "merged": True,
                            "merge_commit_oid": oid,
                            "drifted": False,
                            "error": None,
                        }
                    err = (
                        f"invalid merge_commit_sha: {oid}"
                        if oid
                        else "missing merge_commit_sha"
                    )
                except Exception as exc:  # noqa: BLE001
                    err = str(exc) or type(exc).__name__
                if idx < 2:
                    self._sleep(0.5)
            return {
                "merged": True,
                "merge_commit_oid": "",
                "drifted": False,
                "error": err or "missing merge_commit_sha",
            }
        msg = (res.stderr or res.stdout).strip()
        drifted = any(
            kw in msg.lower()
            for kw in ("409", "422", "match-head", "mismatch", "modified", "expected head")
        )
        return {
            "merged": False,
            "merge_commit_oid": "",
            "drifted": drifted,
            "error": msg or str(res.exit_code),
        }

    def _effective_repos(self, params: Mapping[str, Any]) -> tuple[str, ...]:
        opts = params.get("options")
        if isinstance(opts, Mapping) and isinstance(opts.get("repos"), Sequence) and not isinstance(
            opts.get("repos"), (str, bytes)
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
        default_repo = next((r for r in repos if r != "*"), "")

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
        try:
            data = gh_api(self._runner, f"repos/{repo}/issues/{num}") or {}
            state = str(data.get("state") or "")
            ok = state.upper() == "OPEN" and "pull_request" not in data
            return {
                "valid": ok,
                "state": state.lower(),
                "error": None if ok else "closed/pr",
            }
        except (ForgeError, RuntimeError, ValueError) as exc:
            return {"valid": False, "state": "error", "error": str(exc)}

    def ensure_plan_tickets(self, params: dict[str, Any]) -> dict[str, Any]:
        plan = params.get("plan")
        if not isinstance(plan, Sequence) or not plan:
            raise ValueError("empty plan")
        repos = self._effective_repos(params)
        repo = next((r for r in repos if r != "*"), "")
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

    def guard_eval(self, params: dict[str, Any]) -> dict[str, Any]:
        tool_name = str(params.get("tool_name") or "")
        raw_tokens = params.get("tokens")
        tokens: list[str]
        if isinstance(raw_tokens, Sequence) and not isinstance(raw_tokens, (str, bytes)):
            tokens = [str(t) for t in raw_tokens]
        else:
            args = params.get("args")
            if isinstance(args, Sequence) and not isinstance(args, (str, bytes)):
                tokens = [str(t) for t in args]
            else:
                tokens = []
        return {"decision": _eval_gh_guard(self._gh_guard, tool_name, tokens)}


def main(argv: list[str] | None = None) -> int:
    return run_cli(GitHubApp, "delivery-gate github forge/tracker/guard app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
