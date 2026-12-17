"""GitHub Issues TrackerPort app (api_version: 1)."""

from __future__ import annotations

import hashlib
import inspect
import json
import os
import re
import secrets
import shlex
import subprocess
import sys
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, blocked_infra_error, run_cli  # noqa: E402

REPO_ISSUE_RE = re.compile(r"(?<![\w.-])([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)\b")
BARE_ISSUE_RE = re.compile(
    r"(?<![\w/&#.-])#(?![0-9a-fA-F]{6}(?![0-9a-fA-F]))(\d+)(?![\w-])"
)
BRANCH_ISSUE_RE = re.compile(r"(?:^|[/\s_-])issue[-_/](\d+)(?=$|[/\s_-])", re.I)
BRANCH_NUM_SLUG_RE = re.compile(r"(?:^|/)(\d+)(?=-[A-Za-z][A-Za-z0-9_-]*(?:$|/))")
BRANCH_TAIL_NUM_RE = re.compile(r"^[A-Za-z][A-Za-z0-9_-]*/(\d+)$")
PART_OF_RE = re.compile(
    r"\bpart\s+of\s+(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))?#(\d+)\b",
    re.I,
)
_CHECKLIST_LINE_RE = re.compile(r"^- \[( |x|X)\]\s+([^\s:]+):\s*(.*)$")
_NOT_FOUND_RE = re.compile(
    r"\bHTTP\s+404\b|\b404\s+Not\s+Found\b|\bNot\s+Found\s*\(HTTP\s*404\)|\bHTTP\s+410\b|\bgh:\s*Not\s+Found\b",
    re.I,
)
MUTATING_FILE_TOOLS = frozenset(
    "slot_edit slot_write slot_put write_file edit_file write_to_file "
    "replace_file_content multi_replace_file_content delete_file move_file "
    "create_file notebook_edit".split()
)
_CMD_ARG_KEYS = ("CommandLine", "commandLine", "command", "cmd", "argv")
_SHELL_OPS = frozenset(("&&", "||", ";", "|", "&", "\n"))
_GH_VAL_FLAGS = frozenset(("-R", "--repo", "--hostname"))
_GH_VAL_PFXS = ("-R", "--repo=", "--hostname=")


@dataclass(frozen=True)
class ExecResult:
    exit_code: int
    stdout: str
    stderr: str


Runner = Callable[..., ExecResult]


class TrackerError(RuntimeError):
    pass


class TrackerNotFoundError(TrackerError):
    pass


class TrackerInfraError(TrackerError):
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
    try:
        res = _invoke_runner(runner, cmd, json.dumps(payload) if has_payload else None)
    except OSError as exc:
        raise TrackerInfraError(str(exc)) from exc
    if res.exit_code:
        msg = (res.stderr or res.stdout).strip() or f"gh exited {res.exit_code}"
        if _NOT_FOUND_RE.search(msg):
            raise TrackerNotFoundError(msg)
        raise TrackerInfraError(msg)
    if not res.stdout.strip():
        return None
    try:
        return json.loads(res.stdout)
    except ValueError as exc:
        raise TrackerInfraError(f"invalid gh JSON: {exc}") from exc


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


def _merge_checklist_body(
    existing_body: str,
    pm: str,
    sb: str,
    pid: str,
    plan: Sequence[Mapping[str, Any]],
) -> str:
    checked_ids: set[str] = set()
    non_checklist: list[str] = []
    if existing_body.strip():
        for line in existing_body.splitlines():
            m = _CHECKLIST_LINE_RE.match(line.strip())
            if m:
                if m.group(1).lower() == "x":
                    checked_ids.add(m.group(2))
            else:
                non_checklist.append(line)
    else:
        non_checklist = [pm, sb]
    checklist_lines = [
        f"- [{'x' if str(t['task_id']) in checked_ids else ' '}] {t['task_id']}: {t['title']} (Part of {pid})"
        for t in plan
    ]
    return "\n".join([*non_checklist, *checklist_lines])


def _dec(action: str, reason: str = "") -> dict[str, Any]:
    return {"decision": {"action": action, **({"reason": reason} if reason else {})}}


def _is_link(p: Path) -> bool:
    return p.is_symlink() or bool(getattr(p, "is_junction", lambda: False)())


def _state_dir(env: Mapping[str, str], ctx: Mapping[str, Any]) -> Path:
    for v in (ctx.get("state_dir"), env.get("state_dir"), os.environ.get("PR_GATE_STATE_DIR")):
        if isinstance(v, str) and v.strip():
            return Path(v.strip()).expanduser()
    h = env.get("home_dir") or os.environ.get("DELIVERY_GATE_HOME")
    return Path(h).expanduser() / "state" if h else Path.home() / ".delivery-gate" / "state"


def _read_cache(sd: Path, p: Path, ws: str, br: str) -> bool:
    if any(_is_link(x) for x in (sd, p.parent, p)) or not p.is_file():
        return False
    try:
        d = json.loads(p.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return False
    return isinstance(d, Mapping) and d.get("workspace_id") == ws and d.get("branch") == br and d.get("state") == "open"


def _write_cache(sd: Path, p: Path, payload: Mapping[str, Any]) -> None:
    par = p.parent
    if any(_is_link(x) for x in (sd, par, p)):
        return
    par.mkdir(parents=True, exist_ok=True)
    if _is_link(par) or _is_link(p):
        return
    tmp = par / f".ghig-{os.getpid()}-{secrets.token_hex(6)}"
    try:
        with os.fdopen(os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w", encoding="utf-8") as fh:
            json.dump(dict(payload), fh)
        os.replace(tmp, p)
    except BaseException:
        tmp.unlink(missing_ok=True)
        raise


def _unwrap_tool(tool_name: str, args: Any) -> tuple[str, Any]:
    tn, cur = tool_name.strip().rsplit(":", 1)[-1].rsplit("__", 1)[-1], args
    if tn == "call_mcp_tool" and isinstance(cur, Mapping):
        if inner := str(cur.get("ToolName") or cur.get("tool_name") or cur.get("name") or "").strip():
            tn = inner.rsplit(":", 1)[-1].rsplit("__", 1)[-1]
        ra = cur.get("Arguments") if "Arguments" in cur else cur.get("arguments")
        if isinstance(ra, str):
            try:
                ra = json.loads(ra)
            except ValueError:
                ra = {}
        cur = ra
    if tn.startswith("mcp_"):
        for k in (*MUTATING_FILE_TOOLS, "slot_exec"):
            if tn.endswith("_" + k):
                return k, cur
        parts = tn.split("_", 2)
        tn = parts[2] if len(parts) == 3 and parts[2] else tn
    return tn, cur


def _sh_split(s: str) -> list[str]:
    try:
        return shlex.split(s, posix=True)
    except ValueError:
        return s.split()


def _is_gh_issue_create(tokens: Sequence[str], args: Any) -> bool:
    toks = [t for t in tokens if isinstance(t, str)]
    if not toks and isinstance(args, Mapping):
        for k in _CMD_ARG_KEYS:
            v = args.get(k)
            if isinstance(v, str) and v.strip():
                toks = _sh_split(v)
                break
            if isinstance(v, Sequence) and not isinstance(v, (str, bytes)) and v:
                toks = [str(x) for x in v if isinstance(x, str)]
                break
    segs, cur = [], []
    for t in toks:
        if t in _SHELL_OPS:
            if cur:
                segs.append(cur)
                cur = []
        else:
            cur.append(t)
    if cur:
        segs.append(cur)
    for seg in segs:
        if seg and seg[0].replace("\\", "/").rsplit("/", 1)[-1].lower().removesuffix(".exe") in ("sh", "bash", "dash", "zsh") and "-c" in seg[1:4]:
            idx = seg.index("-c", 1, 4)
            if idx + 1 >= len(seg):
                continue
            seg = _sh_split(seg[idx + 1])
        if not seg or seg[0].replace("\\", "/").rsplit("/", 1)[-1].lower().removesuffix(".exe") != "gh":
            continue
        words, i = [], 1
        while i < len(seg) and len(words) < 2:
            tok = seg[i]
            if tok == "--":
                words.extend(str(x).lower() for x in seg[i + 1 : i + 3 - len(words)])
                break
            if tok in _GH_VAL_FLAGS:
                i += 2
            elif any(tok.startswith(p) and len(tok) > len(p) for p in _GH_VAL_PFXS) or (tok.startswith("-") and tok != "-"):
                i += 1
            else:
                words.append(tok.lower())
                i += 1
        if words[:2] == ["issue", "create"]:
            return True
    return False


def _norm_state(raw: Any) -> str:
    u = str(raw or "").upper()
    return "open" if u == "OPEN" else ("closed" if u == "CLOSED" else "unknown")


def _tr_res(valid: bool, status: str, state: str, error: str | None, tickets: list[dict[str, Any]]) -> dict[str, Any]:
    return {"valid": valid, "status": status, "state": state, "error": error, "tickets": tickets}


class GitHubIssuesApp(StdioApp):
    name = "github-issues"
    version = "0.3.0"
    provides = ("tracker", "guard")
    capabilities = ("plan_sync",)

    def __init__(self, *, runner: Runner | None = None) -> None:
        super().__init__()
        self._runner: Runner = runner or run_cmd
        self._repos: tuple[str, ...] = ()
        self._default_repo = ""

        self.register("tracker.health", self.health)
        self.register("tracker.extract_refs", self.extract_refs)
        self.register("tracker.validate_open", self.validate_open)
        self.register("tracker.get_tickets", self.get_tickets)
        self.register("tracker.ensure_plan_tickets", self.ensure_plan_tickets)
        self.register("guard.eval", self.guard_eval)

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

    def health(self, params: dict[str, Any]) -> dict[str, Any]:
        try:
            res = _invoke_runner(self._runner, ["gh", "auth", "status"])
        except (OSError, TrackerError, RuntimeError) as exc:
            return {
                "ok": False,
                "status": "BLOCKED_INFRA",
                "error": str(exc),
                "reason": str(exc),
            }
        if res.exit_code != 0:
            msg = (res.stderr or res.stdout).strip() or f"gh auth status exited {res.exit_code}"
            return {
                "ok": False,
                "status": "BLOCKED_INFRA",
                "error": msg,
                "reason": msg,
            }
        return {
            "ok": True,
            "status": "OK",
            "repos": list(self._effective_repos(params)),
            "output": (res.stdout or res.stderr).strip(),
        }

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
            if "://" not in text:
                for pat in (BRANCH_ISSUE_RE, BRANCH_NUM_SLUG_RE):
                    for match in pat.finditer(text):
                        key = f"{default_repo}#{match.group(1)}"
                        if int(match.group(1)) > 0 and key not in seen:
                            add(key, match.group(0).lstrip("/"))
                if " " not in text and ":" not in text and "." not in text:
                    tail_m = BRANCH_TAIL_NUM_RE.match(text)
                    if tail_m and int(tail_m.group(1)) > 0 and f"{default_repo}#{tail_m.group(1)}" not in seen:
                        add(f"{default_repo}#{tail_m.group(1)}", tail_m.group(0))
        return {"refs": out}

    def _parse_ref(self, raw_ref: Any, repos: tuple[str, ...]) -> tuple[str | None, str | None, str | None, str | None]:
        key = (str(raw_ref.get("key") or "") if isinstance(raw_ref, Mapping) else str(raw_ref or "")).strip()
        if "#" not in key:
            return None, None, "invalid", "missing #"
        repo, num = key.split("#", 1)
        if not repo:
            repo = next((r for r in repos if r != "*"), self._default_repo)
        if not repo or "/" not in repo or not num.isdigit():
            return None, None, "invalid", "invalid issue key"
        if "*" not in repos and repo.lower() not in {r.lower() for r in repos}:
            return None, None, "out_of_scope", f"repo {repo} not in allowed repos"
        return repo, num, None, None

    def _fetch_ticket(
        self, repo: str, num: str, repos: tuple[str, ...], *, fetch_parent: bool = True
    ) -> tuple[bool, str, str | None, dict[str, Any] | None]:
        data = gh_api(self._runner, f"repos/{repo}/issues/{num}") or {}
        raw_state = str(data.get("state") or "")
        if "pull_request" in data:
            return False, raw_state.lower(), "closed/pr", None
        ok = raw_state.upper() == "OPEN"
        tkey, body = f"{repo}#{num}", str(data.get("body") or "")
        parent: dict[str, Any] | None = None
        if fetch_parent and body and (pm := PART_OF_RE.search(body)):
            p_repo, p_num = pm.group(1) or repo, pm.group(2)
            p_key = f"{p_repo}#{p_num}"
            if p_key.lower() != tkey.lower() and ("*" in repos or p_repo.lower() in {r.lower() for r in repos}):
                try:
                    pdata = gh_api(self._runner, f"repos/{p_repo}/issues/{p_num}") or {}
                except TrackerNotFoundError:
                    pdata = None
                if isinstance(pdata, Mapping) and "pull_request" not in pdata:
                    parent = {
                        "key": p_key,
                        "title": str(pdata.get("title") or ""),
                        "body": str(pdata.get("body") or ""),
                        "state": _norm_state(pdata.get("state")),
                    }
        ticket = {
            "key": tkey,
            "title": str(data.get("title") or ""),
            "body": body,
            "state": _norm_state(raw_state),
            "parent": parent,
        }
        return ok, raw_state.lower(), None if ok else "closed/pr", ticket

    def validate_open(self, params: dict[str, Any]) -> dict[str, Any]:
        repos = self._effective_repos(params)
        raw_ref = params.get("ref") if params.get("ref") is not None else params.get("key")
        repo, num, err_st, err_msg = self._parse_ref(raw_ref, repos)
        if err_st or not repo or not num:
            return _tr_res(False, "INVALID", err_st or "invalid", err_msg or "invalid issue key", [])
        try:
            ok, st, err, ticket = self._fetch_ticket(repo, num, repos, fetch_parent=True)
            return _tr_res(ok, "VALID" if ok else "INVALID", st, err, [ticket] if ticket else [])
        except TrackerNotFoundError as exc:
            return _tr_res(False, "INVALID", "not_found", str(exc), [])
        except (TrackerError, OSError, RuntimeError, ValueError) as exc:
            return _tr_res(False, "BLOCKED_INFRA", "error", str(exc), [])

    def get_tickets(self, params: dict[str, Any]) -> dict[str, Any]:
        repos = self._effective_repos(params)
        raw_refs = params.get("refs")
        if not isinstance(raw_refs, Sequence) or isinstance(raw_refs, (str, bytes)):
            return {"valid": False, "status": "INVALID", "tickets": []}
        tickets: list[dict[str, Any]] = []
        for raw_ref in raw_refs:
            repo, num, err_st, _ = self._parse_ref(raw_ref, repos)
            if err_st or not repo or not num:
                continue
            try:
                _, _, _, ticket = self._fetch_ticket(repo, num, repos, fetch_parent=True)
            except TrackerNotFoundError:
                continue
            except (TrackerError, OSError, RuntimeError, ValueError) as exc:
                return _tr_res(False, "BLOCKED_INFRA", "error", str(exc), [])
            if ticket is not None:
                tickets.append(ticket)
        any_open = any(t["state"] == "open" for t in tickets)
        return {"valid": any_open, "status": "VALID" if any_open else "INVALID", "tickets": tickets}

    def guard_eval(self, params: dict[str, Any]) -> dict[str, Any]:
        tool, args = _unwrap_tool(str(params.get("tool_name") or ""), params.get("args"))
        raw_toks = params.get("tokens")
        toks = [str(t) for t in raw_toks] if isinstance(raw_toks, Sequence) and not isinstance(raw_toks, (str, bytes)) else []
        if _is_gh_issue_create(toks, args):
            return _dec("allow", "ticket creation allowed")
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        roles = ctx.get("active_roles")
        if isinstance(roles, Mapping) and isinstance(roles.get("tracker"), Mapping) and roles["tracker"].get("enabled") is False:
            return _dec("allow", "tracker role disabled")
        if tool not in MUTATING_FILE_TOOLS or (not isinstance(args, Mapping) and not any(t.strip() and not t.strip().startswith("-") for t in toks)):
            return _dec("allow")
        if isinstance(tkts := ctx.get("tickets"), Sequence) and not isinstance(tkts, (str, bytes)) and tkts:
            if any(isinstance(t, Mapping) and str(t.get("state") or "").lower() == "open" for t in tkts):
                return _dec("allow", "open ticket in context")
            return _dec("deny", "no open issue in context")
        ws_id, br = str(ctx.get("workspace_id") or ""), str(ctx.get("branch") or "")
        sd = _state_dir(self.env, ctx)
        cp = sd / "github_issues_guard" / f"{hashlib.sha256(f'{ws_id}\\n{br}'.encode()).hexdigest()}.json"
        if _read_cache(sd, cp, ws_id, br):
            return _dec("allow", "cached open issue")
        opts = params.get("options") if isinstance(params.get("options"), Mapping) else ctx.get("options")
        ext_opts = dict(opts) if isinstance(opts, Mapping) else {}
        refs = next((r for c in (str(ctx.get("task_id") or ""), br) if c.strip() and (r := self.extract_refs({"text": c, "options": ext_opts})["refs"])), [])
        if not refs:
            return _dec("deny", "no issue ref in task_id or branch")
        repos = self._effective_repos({"options": ext_opts})
        repo, num, err_st, err_msg = self._parse_ref(refs[0], repos)
        if err_st or not repo or not num:
            return _dec("deny", err_msg or "invalid issue ref")
        try:
            ok, st, err, ticket = self._fetch_ticket(repo, num, repos, fetch_parent=False)
        except TrackerNotFoundError as exc:
            return _dec("deny", f"not found: {exc}")
        except (TrackerError, OSError, RuntimeError, ValueError) as exc:
            return _dec("deny", f"BLOCKED_INFRA: {exc}")
        if not ok or ticket is None:
            return _dec("deny", f"{repo}#{num} is {st} ({err})")
        _write_cache(sd, cp, {"workspace_id": ws_id, "branch": br, "key": ticket["key"], "state": "open", "updated_at": datetime.now(timezone.utc).isoformat()})
        return _dec("allow", "open issue verified")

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
        try:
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
            pid = f"{repo}#{pnum}"
            if len(plan) <= 3:
                existing_body = str(parent.get("body") or "")
                new_body = _merge_checklist_body(existing_body, pm, sb, pid, plan)
                if new_body != existing_body:
                    gh_api(
                        self._runner,
                        f"{ep}/{pnum}",
                        method="PATCH",
                        payload={"body": new_body},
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
                legacy_cm = f"<!-- task:#{pnum}:{tid} -->"
                child = next(
                    (
                        i
                        for i in issues
                        if _tracker_hit(i, "body", cm, f"Part of {pid}", tid)
                        or _tracker_hit(i, "body", legacy_cm, f"Part of #{pnum}", tid)
                    ),
                    None,
                )
                if not child:
                    deps_list = task.get("depends_on") or ()
                    deps = f"\nBlocked by: {','.join(deps_list)}" if deps_list else ""
                    child = post(
                        f"[{tid}] {task['title']}",
                        f"{cm}\nPart of {pid}\n{tid}\n{task.get('branch', '')}{deps}",
                    )
                slice_tickets[tid] = f"{repo}#{child['number']}"
            return {
                "parent_id": pid,
                "slice_tickets": slice_tickets,
                "mode": "sub_issues",
            }
        except (TrackerInfraError, OSError) as exc:
            raise blocked_infra_error(str(exc)) from exc


def main(argv: list[str] | None = None) -> int:
    return run_cli(GitHubIssuesApp, "delivery-gate github-issues tracker app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
