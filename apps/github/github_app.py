"""GitHub ForgePort and gh CLI guard app (api_version: 1)."""

from __future__ import annotations

import inspect
import json
import re
import subprocess
import sys
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Callable, Mapping, NoReturn, Sequence
from urllib.parse import quote as _url_quote

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import ProtoError, StdioApp, blocked_infra_error, run_cli  # noqa: E402

API_MUT_RE = re.compile(r"/(?:reviews|statuses|check-runs)(?:$|[/?])")
GH_GUARD_DEFAULTS: dict[str, str] = {
    "pr_create_slot": "allow",
    "pr_create": "ask",
    "pr_close": "ask",
    "pr_reopen": "ask",
    "pr_review": "ask",
    "pr_merge_admin": "deny",
}
_GH_GUARD_VERDICTS = frozenset(("allow", "ask", "deny"))
_GH_GLOBAL_VALUE_FLAGS = frozenset(("-R", "--repo", "--hostname"))
_GH_GLOBAL_VALUE_PREFIXES = ("-R", "--repo=", "--hostname=")
_INFRA_ERR_RE = re.compile(
    r"(?:"
    r"\bhttp\s+(?:401|403|500|502|503|504)\b"
    r"|\b(?:401|403|500|502|503|504)\s+(?:unauthorized|forbidden|bad credentials|internal server error|bad gateway|service unavailable|gateway timeout)"
    r"|bad credentials|requires authentication|not logged into|gh auth login|to get started with github cli"
    r"|authentication failed|invalid token|token expired|bad token|unauthorized|forbidden"
    r"|resource not accessible|rate limit|secondary rate limit|saml"
    r"|internal server error|bad gateway|service unavailable|gateway timeout"
    r"|error connecting to|connection refused|connection reset|connection timed out"
    r"|timed out|\btimeout\b|context deadline exceeded|dial tcp|no such host|could not resolve host"
    r"|temporary failure in name resolution|network is unreachable|unexpected eof|\btls\b|\bssl\b"
    r"|command not found|not recognized as an internal or external command"
    r"|no such file or directory"
    r")",
    re.I,
)
_INVALID_PARAMS_RE = re.compile(
    r"(?:\bhttp\s+422\b|unprocessable entity|validation failed)",
    re.I,
)


@dataclass(frozen=True)
class ExecResult:
    exit_code: int
    stdout: str
    stderr: str


Runner = Callable[..., ExecResult]


class ForgeError(ProtoError):
    def __init__(self, message: str, *, code: str = "FORGE_ERROR") -> None:
        super().__init__(code, message)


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


def _is_infra_error(msg: str, exit_code: int = 1) -> bool:
    if exit_code == 127:
        return True
    return bool(_INFRA_ERR_RE.search(msg))


def _raise_gh_error(res: ExecResult, default_msg: str = "gh command failed") -> NoReturn:
    msg = (res.stderr or res.stdout).strip() or f"{default_msg} (exit {res.exit_code})"
    if _is_infra_error(msg, res.exit_code):
        raise blocked_infra_error(msg)
    if _is_404(msg):
        raise ProtoError("NOT_FOUND", msg)
    if _INVALID_PARAMS_RE.search(msg):
        raise ProtoError("INVALID_PARAMS", msg)
    raise ForgeError(msg)


def _invoke_runner(
    runner: Runner, cmd: Sequence[str], inp: str | None = None
) -> ExecResult:
    try:
        if inp is None:
            return runner(cmd)
        params = inspect.signature(runner).parameters
        if "input_text" in params or any(
            p.kind == inspect.Parameter.VAR_KEYWORD for p in params.values()
        ):
            return runner(cmd, input_text=inp)
        return runner(cmd, inp)
    except OSError as exc:
        raise blocked_infra_error(f"gh CLI unavailable: {exc}") from exc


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
        _raise_gh_error(res)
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


def _strip_gh_flags(args: Sequence[str]) -> tuple[str, str, list[str]]:
    n = len(args)
    i = 0
    while i < n:
        tok = str(args[i])
        if tok == "--":
            i += 1
            break
        if tok in _GH_GLOBAL_VALUE_FLAGS:
            i += 2
            continue
        if any(
            tok.startswith(p) and len(tok) > len(p)
            for p in _GH_GLOBAL_VALUE_PREFIXES
        ):
            i += 1
            continue
        if tok.startswith("-") and tok != "-":
            i += 1
            continue
        break
    if i >= n:
        return "", "", []
    sub = str(args[i]).lower()
    rest = [str(a) for a in args[i + 1 :]]
    act = ""
    j = 0
    while j < len(rest):
        tok = rest[j]
        if tok == "--":
            if j + 1 < len(rest):
                act = rest[j + 1].lower()
            break
        if tok in _GH_GLOBAL_VALUE_FLAGS:
            j += 2
            continue
        if any(
            tok.startswith(p) and len(tok) > len(p)
            for p in _GH_GLOBAL_VALUE_PREFIXES
        ):
            j += 1
            continue
        if tok.startswith("-") and tok != "-":
            j += 1
            continue
        act = tok.lower()
        break
    return sub, act, rest


_FORGED_MARKER_RE = re.compile(r"<!--\s*[A-Za-z0-9_-]+\s*:", re.I)
_PR_MERGE_VALUE_FLAGS = frozenset(
    ("-t", "--subject", "-b", "--body", "-F", "--body-file", "--match-head-commit", "--author-email", "-R", "--repo")
)
_PR_REVIEW_VALUE_FLAGS = frozenset(("-b", "--body", "-F", "--body-file", "-R", "--repo"))
_API_OTHER_VALUE_FLAGS = frozenset(
    ("-H", "--header", "-q", "--jq", "-t", "--template", "--cache", "--hostname", "-p", "--preview")
)


def _has_help_before_ddash(rest: Sequence[str], value_flags: frozenset[str]) -> bool:
    i = 0
    while i < len(rest):
        tok = rest[i]
        if tok == "--":
            return False
        if tok in value_flags:
            i += 2
            continue
        if tok in ("-h", "--help"):
            return True
        i += 1
    return False


def _eval_gh_review_comment(rest: Sequence[str]) -> str:
    """Return 'forged', 'allow_comment', or 'policy'."""
    if any(_FORGED_MARKER_RE.search(tok) for tok in rest):
        return "forged"
    has_comment = False
    has_approve_or_req = False
    has_body_file = False
    i = 0
    while i < len(rest):
        tok = rest[i]
        if tok == "--":
            break
        if tok in ("-F", "--body-file") or tok.startswith("--body-file=") or (tok.startswith("-F") and len(tok) > 2):
            has_body_file = True
        if tok in _PR_REVIEW_VALUE_FLAGS:
            i += 2
            continue
        if tok in ("--comment", "-c"):
            has_comment = True
        elif tok in ("--approve", "-a", "--request-changes", "-r"):
            has_approve_or_req = True
        i += 1
    if has_comment and not has_approve_or_req and not has_body_file:
        return "allow_comment"
    return "policy"


def _eval_gh_api_guard(rest: Sequence[str], joined: str) -> dict[str, Any] | None:
    deny = lambda reason="blocked": _guard_decision("deny", reason)
    method: str | None = None
    has_body_flags = False
    has_input_flag = False
    has_at_file = False
    fields: list[str] = []
    positionals: list[str] = []
    after_ddash = False
    i = 0
    while i < len(rest):
        tok = rest[i]
        if not after_ddash and tok == "--":
            after_ddash = True
            i += 1
            continue
        if not after_ddash:
            if tok in ("-X", "--method") and i + 1 < len(rest):
                method = rest[i + 1]
                i += 2
                continue
            if tok.startswith("--method="):
                method = tok.split("=", 1)[1]
                i += 1
                continue
            if tok.startswith("-X") and len(tok) > 2:
                method = tok[2:]
                i += 1
                continue
            if tok == "--input":
                has_input_flag = True
                has_body_flags = True
                i += 2
                continue
            if tok.startswith("--input="):
                has_input_flag = True
                has_body_flags = True
                i += 1
                continue
            if tok in ("-f", "--raw-field", "-F", "--field") and i + 1 < len(rest):
                val = rest[i + 1]
                has_body_flags = True
                fields.append(val)
                if tok in ("-F", "--field") and (val.startswith("@") or "=@" in val):
                    has_at_file = True
                i += 2
                continue
            if tok.startswith(("--raw-field=", "--field=")):
                is_typed = tok.startswith("--field=")
                val = tok.split("=", 1)[1]
                has_body_flags = True
                fields.append(val)
                if is_typed and (val.startswith("@") or "=@" in val):
                    has_at_file = True
                i += 1
                continue
            if len(tok) > 2 and tok[:2] in ("-f", "-F"):
                is_typed = tok.startswith("-F")
                val = tok[2:]
                has_body_flags = True
                fields.append(val)
                if is_typed and (val.startswith("@") or "=@" in val):
                    has_at_file = True
                i += 1
                continue
            if tok in _API_OTHER_VALUE_FLAGS:
                i += 2
                continue
            if tok.startswith("-") and tok != "-":
                i += 1
                continue
        positionals.append(tok.lstrip("/"))
        i += 1

    is_graphql = any(p.split("?", 1)[0].lower() == "graphql" for p in positionals)
    if is_graphql or re.search(r"(?:merge|close)PullRequest|enablePullRequestAutoMerge", joined, re.I):
        if has_input_flag or has_at_file:
            return deny("gh api graphql file/input query is blocked")
        query_vals = [v.split("=", 1)[1] for v in fields if v.lower().startswith("query=")]
        if not query_vals:
            return deny("gh api graphql requires an inline query")
        if any(
            re.search(r"\bmutation\b|(?:merge|close)PullRequest|enablePullRequestAutoMerge", v, re.I)
            for v in fields
        ):
            return deny("gh api graphql mutation is blocked")
        return None

    methods = ("POST", "PUT", "PATCH", "DELETE")
    eff_method = method.upper() if method else ("POST" if has_body_flags else "GET")
    check_paths = positionals or [a.lstrip("/") for a in rest]
    for path in check_paths:
        if re.search(r"/merge(?:$|\?)", path):
            if eff_method == "GET" and not has_body_flags and re.search(r"/pulls/\d+/merge(?:$|\?)", path):
                continue
            return deny("gh api merge/auto-merge mutation is blocked")
    if eff_method in methods and any(API_MUT_RE.search(a.lstrip("/")) for a in rest):
        return deny("gh api check/status/review mutation is blocked")
    return None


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
    sub, act, rest = _strip_gh_flags(tokens[1:])
    if not sub:
        return None
    joined = " ".join(rest)
    deny = lambda reason="blocked": _guard_decision("deny", reason)

    if (sub, act) == ("repo", "delete"):
        return deny("gh repo delete is blocked")
    if sub == "pr" and re.search(r"--add-label(?:=|\s+)\S*no-review", joined, re.I):
        return deny("no-review label is blocked")
    if sub == "pr" and act == "create":
        tn = str(tool_name or "").strip()
        key = (
            "pr_create_slot"
            if (tn == "slot_exec" or (tn.startswith("mcp_") and tn.endswith("_slot_exec")))
            else "pr_create"
        )
        return _guard_decision(policy[key], f"gh pr create ({key})")
    if sub == "pr" and act == "review":
        verdict = _eval_gh_review_comment(rest)
        if verdict == "forged":
            return deny("forged review/gate marker is blocked")
        if verdict == "allow_comment":
            return None
        return _guard_decision(policy["pr_review"], "gh pr review")
    if sub == "pr" and act in ("close", "reopen"):
        return _guard_decision(policy[f"pr_{act}"], f"gh pr {act}")
    if (sub, act) == ("pr", "merge"):
        if _has_help_before_ddash(rest, _PR_MERGE_VALUE_FLAGS):
            return None
        return deny("gh pr merge is blocked; use gate_merge or delivery-gate <PR> --merge")
    if sub != "api":
        return None
    return _eval_gh_api_guard(rest, joined)


class GitHubApp(StdioApp):
    name = "github"
    version = "0.3.0"
    provides = ("forge", "guard")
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
        self._default_repo = ""

        self.register("forge.fetch_pr_snapshot", self.fetch_pr_snapshot)
        self.register("forge.find_open_prs_by_head", self.find_open_prs_by_head)
        self.register("forge.compare_commits", self.compare_commits)
        self.register("forge.ensure_remote_branch", self.ensure_remote_branch)
        self.register("forge.create_pr", self.create_pr)
        self.register("forge.assign_pr", self.assign_pr)
        self.register("forge.post_comment", self.post_comment)
        self.register("forge.current_actor", self.current_actor)
        self.register("forge.approve_pr", self.approve_pr)
        self.register("forge.squash_merge", self.squash_merge)

        self.register("guard.eval", self.guard_eval)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        self._default_repo = str(self.config.get("repo") or "")
        opts = self.config.get("options")
        opts_map = opts if isinstance(opts, Mapping) else {}
        protect_wf = bool(opts_map.get("protect_workflows", True))
        self.protected_path_globs = (".github/workflows/**",) if protect_wf else ()
        self._gh_guard = _resolve_gh_guard(opts_map.get("gh_guard"))

    def _require_repo(self, params: Mapping[str, Any]) -> str:
        repo = str(params.get("repo") or self._default_repo).strip()
        if not repo:
            raise ValueError("missing repo")
        return repo

    @staticmethod
    def _require_pr_number(params: Mapping[str, Any]) -> int:
        raw_pr = params["pr_number"]
        if isinstance(raw_pr, bool):
            raise ValueError("pr_number must be an integer")
        pr_number = int(raw_pr)
        if pr_number <= 0:
            raise ValueError("pr_number must be positive")
        return pr_number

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
            if res.exit_code != 0:
                msg = (res.stderr or res.stdout).strip()
                if _is_infra_error(msg, res.exit_code):
                    raise blocked_infra_error(msg or "gh pr view failed")
                return "ERROR"
            if not res.stdout.strip():
                return "ERROR"
            data = json.loads(res.stdout)
            if not isinstance(data, Mapping) or "reviewDecision" not in data:
                return "ERROR"
            return _s(data, "reviewDecision").strip().upper()
        except ProtoError as exc:
            if exc.code == "BLOCKED_INFRA":
                raise
            return "ERROR"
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
        repo = self._require_repo(params)
        pr_number = self._require_pr_number(params)
        base = f"pulls/{pr_number}"
        list_fn = lambda sub, key=None: gh_list(self._runner, f"repos/{repo}/{sub}", key)
        pr = gh_api(self._runner, f"repos/{repo}/{base}")
        sha = _s(pr.get("head"), "sha")
        try:
            files = [_changed_file(f) for f in list_fn(f"{base}/files")]
            files_status = "ok"
        except ProtoError as exc:
            if exc.code == "BLOCKED_INFRA":
                raise
            files, files_status = [], "error"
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
        repo = self._require_repo(params)
        head_ref = str(params["head_ref"]).strip()
        if not head_ref:
            raise ValueError("missing head_ref")
        qh = head_ref if ":" in head_ref else f"{repo.split('/', 1)[0]}:{head_ref}"
        prs = gh_list(self._runner, f"repos/{repo}/pulls?state=open&head={_url_quote(qh)}")
        return {"prs": [_pr_snapshot(repo, p) for p in prs]}

    def compare_commits(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = self._require_repo(params)
        base_oid = str(params["base_oid"]).strip()
        head_oid = str(params["head_oid"]).strip()
        if not base_oid or not head_oid:
            raise ValueError("missing base_oid or head_oid")
        data = gh_api(self._runner, f"repos/{repo}/compare/{base_oid}...{head_oid}") or {}
        files = [_changed_file(f) for f in (data.get("files") or ())]
        return {"files": files, "changed_files": files}

    def ensure_remote_branch(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = self._require_repo(params)
        branch = str(params["branch"]).strip()
        from_ref = str(params["from_ref"]).strip()
        if not branch or not from_ref:
            raise ValueError("missing branch or from_ref")
        rp = f"repos/{repo}"
        head_fn = lambda ref: _invoke_runner(
            self._runner, ["gh", "api", f"{rp}/git/ref/heads/{_url_quote(ref)}"]
        )
        res = head_fn(branch)
        if res.exit_code == 0:
            return {"sha": str(json.loads(res.stdout)["object"]["sha"])}
        err_msg = (res.stderr or res.stdout).strip()
        if _is_infra_error(err_msg, res.exit_code) or not _is_404(err_msg):
            _raise_gh_error(res, "branch lookup failed")
        from_res = head_fn(from_ref)
        if from_res.exit_code == 0:
            oid = str(json.loads(from_res.stdout)["object"]["sha"])
        else:
            from_err = (from_res.stderr or from_res.stdout).strip()
            if _is_infra_error(from_err, from_res.exit_code) or not _is_404(from_err):
                _raise_gh_error(from_res, "base branch lookup failed")
            oid = str(gh_api(self._runner, f"{rp}/commits/{_url_quote(from_ref)}")["sha"])
        gh_api(
            self._runner,
            f"{rp}/git/refs",
            method="POST",
            payload={"ref": f"refs/heads/{branch}", "sha": oid},
        )
        return {"sha": oid}

    def create_pr(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = self._require_repo(params)
        title = str(params["title"]).strip()
        head = str(params["head"]).strip()
        base = str(params["base"]).strip()
        if not title or not head or not base:
            raise ValueError("missing title, head, or base")
        data = gh_api(
            self._runner,
            f"repos/{repo}/pulls",
            method="POST",
            payload={
                "title": title,
                "head": head,
                "base": base,
                "body": str(params.get("body") or ""),
            },
        )
        if not isinstance(data, Mapping) or not data.get("number"):
            raise ForgeError("missing pull request number")
        return {"number": int(data["number"])}

    def assign_pr(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = self._require_repo(params)
        pr_number = self._require_pr_number(params)
        raw_assignees = params.get("assignees")
        if raw_assignees is None:
            raise ValueError("missing assignees")
        if isinstance(raw_assignees, (str, bytes)) or not isinstance(
            raw_assignees, Sequence
        ):
            raise ValueError("assignees must be a sequence of logins")
        assignees: list[str] = []
        seen: set[str] = set()
        for item in raw_assignees:
            if item is None or isinstance(item, bool):
                continue
            login = str(item).strip()
            if login and login not in seen:
                seen.add(login)
                assignees.append(login)
        if not assignees:
            return {"ok": True, "assignees": []}
        res = _invoke_runner(
            self._runner,
            [
                "gh",
                "pr",
                "edit",
                str(pr_number),
                "--repo",
                repo,
                "--add-assignee",
                ",".join(assignees),
            ],
        )
        if res.exit_code:
            _raise_gh_error(res, "assign_pr failed")
        return {"ok": True, "assignees": assignees}

    def post_comment(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = self._require_repo(params)
        pr_number = self._require_pr_number(params)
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
        repo = self._require_repo(params)
        pr_number = self._require_pr_number(params)
        head_sha = str(params["head_sha"]).strip()
        if not head_sha:
            raise ValueError("missing head_sha")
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
            _raise_gh_error(res, "approve_pr failed")
        return {"ok": True}

    def squash_merge(self, params: dict[str, Any]) -> dict[str, Any]:
        repo = self._require_repo(params)
        pr_number = self._require_pr_number(params)
        expected_head_sha = str(params["expected_head_sha"]).strip()
        if not expected_head_sha:
            raise ValueError("missing expected_head_sha")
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
        if _is_infra_error(msg, res.exit_code):
            raise blocked_infra_error(
                msg or f"squash_merge failed (exit {res.exit_code})"
            )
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
    return run_cli(GitHubApp, "delivery-gate github forge/guard app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
