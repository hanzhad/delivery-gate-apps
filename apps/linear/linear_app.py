"""Linear TrackerPort app (api_version: 1)."""

from __future__ import annotations

import hashlib
import json
import os
import re
import secrets
import sys
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, blocked_infra_error, run_cli  # noqa: E402

_IGNORED_KEY_PREFIXES = (
    "UTF",
    "SHA",
    "ISO",
    "UCS",
    "MD",
    "AES",
    "RSA",
    "CRC",
    "BLAKE",
    "FIPS",
    "IEEE",
    "ECMA",
    "ASN",
    "TLS",
)
_IGNORED_BRANCH_PFX_RE = re.compile(r"^(?:SHA|UTF|ISO|CRC|MD|AES|RSA)\d*$")
STRICT_KEY_RE = re.compile(r"\b([A-Z][A-Z0-9]+-\d+)\b")
BRANCH_KEY_RE = re.compile(r"\b([A-Za-z][A-Za-z0-9]+-\d+)\b")
KEY_RE = re.compile(
    r"\b(?!(?:"
    + "|".join(_IGNORED_KEY_PREFIXES)
    + r")-\d+\b)([A-Z][A-Z0-9]+-\d+)\b"
)
_CHECKLIST_LINE_RE = re.compile(r"^- \[( |x|X)\]\s+([^\s:]+):\s*(.*)$")
LINEAR_GRAPHQL_URL = "https://api.linear.app/graphql"
_ISSUE_GQL = (
    "query($id:String!){issue(id:$id){id identifier title description "
    "state{name type} parent{identifier title description state{name type}}}}"
)
MUTATING_FILE_TOOLS = frozenset(
    "slot_edit slot_write slot_put write_file edit_file write_to_file "
    "replace_file_content multi_replace_file_content delete_file move_file "
    "create_file notebook_edit".split()
)
Transport = Callable[[str, Mapping[str, Any]], Mapping[str, Any]]


class LinearInfraError(RuntimeError):
    pass


class LinearNotFoundError(RuntimeError):
    pass


def _nodes(data: Mapping[str, Any], key: str) -> Sequence[Mapping[str, Any]]:
    return (data.get(key) or {}).get("nodes") or ()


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


def _merge_checklist_description(
    existing_desc: str,
    pm: str,
    sb: str,
    pid: str,
    plan: Sequence[Mapping[str, Any]],
) -> str:
    checked_ids: set[str] = set()
    non_checklist: list[str] = []
    if existing_desc.strip():
        for line in existing_desc.splitlines():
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
    tmp = par / f".ling-{os.getpid()}-{secrets.token_hex(6)}"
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
        for known in (*MUTATING_FILE_TOOLS, "save_issue"):
            if tn.endswith("_" + known):
                return known, cur
        parts = tn.split("_", 2)
        tn = parts[2] if len(parts) == 3 and parts[2] else tn
    return tn, cur


def _norm_state(state_obj: Any) -> tuple[bool, str, str]:
    st = state_obj if isinstance(state_obj, Mapping) else {}
    st_type, st_name = str(st.get("type") or "").lower(), str(st.get("name") or "")
    ok = st_type not in ("completed", "canceled")
    norm = "closed" if st_type in ("completed", "canceled") else ("open" if st_type else "unknown")
    return ok, norm, st_name or st_type


def _tr_res(valid: bool, status: str, state: str, error: str | None, tickets: list[dict[str, Any]]) -> dict[str, Any]:
    return {"valid": valid, "status": status, "state": state, "error": error, "tickets": tickets}


class LinearApp(StdioApp):
    name = "linear"
    version = "0.3.0"
    provides = ("tracker", "guard")
    capabilities = ("plan_sync",)

    def __init__(self, *, transport: Transport | None = None) -> None:
        super().__init__()
        self._transport = transport
        self._teams: set[str] = {"*"}
        self._default_team = ""

        self.register("tracker.health", self.health)
        self.register("tracker.extract_refs", self.extract_refs)
        self.register("tracker.validate_open", self.validate_open)
        self.register("tracker.get_tickets", self.get_tickets)
        self.register("tracker.ensure_plan_tickets", self.ensure_plan_tickets)
        self.register("guard.eval", self.guard_eval)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        opts = self.config.get("options")
        opts_map = opts if isinstance(opts, Mapping) else {}
        self._apply_options(opts_map)

    def _apply_options(self, opts_map: Mapping[str, Any]) -> None:
        raw_teams = opts_map.get("teams")
        if isinstance(raw_teams, Sequence) and not isinstance(raw_teams, (str, bytes)):
            teams = {str(t).upper() for t in raw_teams if str(t).strip()}
        else:
            teams = {"*"}
        self._teams = teams or {"*"}
        default_team = opts_map.get("default_team") or next(
            (t for t in sorted(self._teams) if t != "*"), ""
        )
        self._default_team = str(default_team).upper()

    def _effective_teams(self, params: Mapping[str, Any]) -> tuple[set[str], str]:
        opts = params.get("options")
        if isinstance(opts, Mapping):
            raw_teams = opts.get("teams")
            teams = (
                {str(t).upper() for t in raw_teams if str(t).strip()}
                if isinstance(raw_teams, Sequence)
                and not isinstance(raw_teams, (str, bytes))
                else self._teams
            ) or {"*"}
            default_team = str(
                opts.get("default_team")
                or self._default_team
                or next((t for t in sorted(teams) if t != "*"), "")
            ).upper()
            return teams, default_team
        return self._teams, self._default_team

    def _gql(
        self, query: str, variables: Mapping[str, Any] | None = None
    ) -> Mapping[str, Any]:
        if self._transport is not None:
            return self._transport(query, variables or {}).get("data") or {}
        api_key = (
            self.env.get("LINEAR_API_KEY") or os.environ.get("LINEAR_API_KEY") or ""
        ).strip()
        if not api_key:
            raise LinearInfraError("missing LINEAR_API_KEY")
        req = urllib.request.Request(
            LINEAR_GRAPHQL_URL,
            json.dumps({"query": query, "variables": dict(variables or {})}).encode(
                "utf-8"
            ),
            {"Authorization": api_key, "Content-Type": "application/json"},
            method="POST",
        )
        try:
            with urllib.request.urlopen(req, timeout=20) as resp:
                raw_body = resp.read().decode("utf-8")
        except urllib.error.HTTPError as exc:
            raise LinearInfraError(f"HTTP {exc.code}: {exc.reason}") from exc
        except (urllib.error.URLError, OSError) as exc:
            raise LinearInfraError(str(exc)) from exc
        try:
            data = json.loads(raw_body)
        except ValueError as exc:
            raise LinearInfraError(f"invalid Linear JSON: {exc}") from exc
        if data.get("errors"):
            first = data["errors"][0]
            msg = str(
                (first.get("message") if isinstance(first, Mapping) else None)
                or data["errors"]
            )
            if "not found" in msg.lower():
                raise LinearNotFoundError(msg)
            raise LinearInfraError(msg)
        return data.get("data") or {}

    def health(self, params: dict[str, Any]) -> dict[str, Any]:
        teams, _ = self._effective_teams(params)
        try:
            data = self._gql("query{viewer{id}organization{id}teams{nodes{id key}}}")
        except (LinearInfraError, OSError, RuntimeError, ValueError) as exc:
            return {
                "ok": False,
                "status": "BLOCKED_INFRA",
                "error": str(exc),
                "reason": str(exc),
            }
        viewer = data.get("viewer") or {}
        org = data.get("organization") or {}
        return {
            "ok": True,
            "status": "OK",
            "teams": sorted(teams),
            "viewer_id": viewer.get("id"),
            "organization_id": org.get("id"),
        }

    def extract_refs(self, params: dict[str, Any]) -> dict[str, Any]:
        text = str(params.get("text") or "")
        teams, _ = self._effective_teams(params)
        seen: dict[str, str] = {}
        for m in STRICT_KEY_RE.finditer(text):
            seen.setdefault(m.group(1), m.group(1))
        branch_parts = [text] if " " not in text.strip() else [t for t in text.split() if "/" in t]
        for part in branch_parts:
            for m in BRANCH_KEY_RE.finditer(part):
                seen.setdefault(m.group(1).upper(), m.group(1))
        refs = []
        for k, raw in seen.items():
            prefix = k.split("-", 1)[0]
            ignored = prefix in _IGNORED_KEY_PREFIXES or bool(_IGNORED_BRANCH_PFX_RE.match(prefix))
            if prefix in teams or ("*" in teams and not ignored):
                refs.append({"tracker_kind": "linear", "key": k, "raw": raw})
        return {"refs": refs}

    def _parse_ref(self, raw_ref: Any, teams: set[str]) -> tuple[str | None, str | None, str | None]:
        key = (str(raw_ref.get("key") or "") if isinstance(raw_ref, Mapping) else str(raw_ref or "")).strip()
        if not STRICT_KEY_RE.fullmatch(key):
            return None, "invalid", "invalid issue key"
        team_prefix = key.split("-", 1)[0]
        if "*" not in teams and team_prefix not in teams:
            return None, "out_of_scope", f"team {team_prefix} not in allowed teams"
        return key, None, None

    def _fetch_ticket(self, key: str) -> tuple[bool, str, dict[str, Any]] | None:
        issue = self._gql(_ISSUE_GQL, {"id": key}).get("issue")
        if not issue:
            return None
        ok, norm_st, raw_st = _norm_state(issue.get("state"))
        raw_parent = issue.get("parent")
        parent: dict[str, Any] | None = None
        if isinstance(raw_parent, Mapping):
            _, p_norm_st, _ = _norm_state(raw_parent.get("state"))
            parent = {
                "key": str(raw_parent.get("identifier") or ""),
                "title": str(raw_parent.get("title") or ""),
                "body": str(raw_parent.get("description") or ""),
                "state": p_norm_st,
            }
        return ok, raw_st, {
            "key": str(issue.get("identifier") or key),
            "title": str(issue.get("title") or ""),
            "body": str(issue.get("description") or ""),
            "state": norm_st,
            "parent": parent,
        }

    def validate_open(self, params: dict[str, Any]) -> dict[str, Any]:
        teams, _ = self._effective_teams(params)
        raw_ref = params.get("ref") if params.get("ref") is not None else params.get("key")
        key, err_st, err_msg = self._parse_ref(raw_ref, teams)
        if err_st or not key:
            return _tr_res(False, "INVALID", err_st or "invalid", err_msg or "invalid issue key", [])
        try:
            fetched = self._fetch_ticket(key)
            if fetched is None:
                return _tr_res(False, "INVALID", "not_found", "missing", [])
            ok, raw_st, ticket = fetched
            return _tr_res(ok, "VALID" if ok else "INVALID", raw_st, None if ok else f"state:{raw_st}", [ticket])
        except LinearNotFoundError as exc:
            return _tr_res(False, "INVALID", "not_found", str(exc), [])
        except (LinearInfraError, OSError, RuntimeError, ValueError) as exc:
            return _tr_res(False, "BLOCKED_INFRA", "error", str(exc), [])

    def get_tickets(self, params: dict[str, Any]) -> dict[str, Any]:
        teams, _ = self._effective_teams(params)
        raw_refs = params.get("refs")
        if not isinstance(raw_refs, Sequence) or isinstance(raw_refs, (str, bytes)):
            return {"valid": False, "status": "INVALID", "tickets": []}
        tickets: list[dict[str, Any]] = []
        for raw_ref in raw_refs:
            key, err_st, _ = self._parse_ref(raw_ref, teams)
            if err_st or not key:
                continue
            try:
                fetched = self._fetch_ticket(key)
            except LinearNotFoundError:
                continue
            except (LinearInfraError, OSError, RuntimeError, ValueError) as exc:
                return _tr_res(False, "BLOCKED_INFRA", "error", str(exc), [])
            if fetched is not None:
                tickets.append(fetched[2])
        any_open = any(t["state"] == "open" for t in tickets)
        return {"valid": any_open, "status": "VALID" if any_open else "INVALID", "tickets": tickets}

    def guard_eval(self, params: dict[str, Any]) -> dict[str, Any]:
        tool, args = _unwrap_tool(str(params.get("tool_name") or ""), params.get("args"))
        if tool == "save_issue":
            return _dec("allow", "ticket creation allowed")
        raw_toks = params.get("tokens")
        toks = [str(t) for t in raw_toks] if isinstance(raw_toks, Sequence) and not isinstance(raw_toks, (str, bytes)) else []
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
        cp = sd / "linear_guard" / f"{hashlib.sha256(f'{ws_id}\\n{br}'.encode()).hexdigest()}.json"
        if _read_cache(sd, cp, ws_id, br):
            return _dec("allow", "cached open issue")
        opts = params.get("options") if isinstance(params.get("options"), Mapping) else ctx.get("options")
        ext_opts = dict(opts) if isinstance(opts, Mapping) else {}
        refs = next((r for c in (str(ctx.get("task_id") or ""), br) if c.strip() and (r := self.extract_refs({"text": c, "options": ext_opts})["refs"])), [])
        if not refs:
            return _dec("deny", "no issue key in task_id or branch")
        teams, _ = self._effective_teams({"options": ext_opts})
        key, err_st, err_msg = self._parse_ref(refs[0], teams)
        if err_st or not key:
            return _dec("deny", err_msg or "invalid issue key")
        try:
            fetched = self._fetch_ticket(key)
        except LinearNotFoundError as exc:
            return _dec("deny", f"not found: {exc}")
        except (LinearInfraError, OSError, RuntimeError, ValueError) as exc:
            return _dec("deny", f"BLOCKED_INFRA: {exc}")
        if fetched is None:
            return _dec("deny", f"{key} not found")
        ok, raw_st, ticket = fetched
        if not ok:
            return _dec("deny", f"{key} is {raw_st}")
        _write_cache(sd, cp, {"workspace_id": ws_id, "branch": br, "key": ticket["key"], "state": "open", "updated_at": datetime.now(timezone.utc).isoformat()})
        return _dec("allow", "open issue verified")

    def _collect_children(
        self, parent: Mapping[str, Any], parent_uuid: str
    ) -> list[Mapping[str, Any]]:
        conn = parent.get("children") or {}
        nodes: list[Mapping[str, Any]] = [
            c for c in (conn.get("nodes") or ()) if isinstance(c, Mapping)
        ]
        while True:
            page_info = conn.get("pageInfo") or {}
            cursor = page_info.get("endCursor")
            if not page_info.get("hasNextPage") or not cursor:
                break
            page = self._gql(
                "query($id:String!,$after:String){issue(id:$id){children(after:$after){"
                "nodes{id identifier title description state{type} "
                "relations{nodes{type relatedIssue{id identifier}}} "
                "inverseRelations{nodes{type issue{id identifier}}}} "
                "pageInfo{hasNextPage endCursor}}}}",
                {"id": parent_uuid, "after": cursor},
            )
            conn = (page.get("issue") or {}).get("children") or {}
            page_nodes = [
                c for c in (conn.get("nodes") or ()) if isinstance(c, Mapping)
            ]
            if not page_nodes:
                break
            nodes.extend(page_nodes)
        return [
            c
            for c in nodes
            if str((c.get("state") or {}).get("type") or "").lower() != "canceled"
        ]

    def ensure_plan_tickets(self, params: dict[str, Any]) -> dict[str, Any]:
        plan = params.get("plan")
        if not isinstance(plan, Sequence) or not plan:
            raise ValueError("empty plan")
        _, default_team = self._effective_teams(params)
        sb = str(params["staging_branch"])
        pm = f"<!-- plan:{sb} -->"

        def create_issue(**fields: Any) -> Mapping[str, Any]:
            res = self._gql(
                "mutation($i:IssueCreateInput!){issueCreate(input:$i){issue{id identifier}}}",
                {"i": fields},
            )
            return (res.get("issueCreate") or {}).get("issue") or {}

        try:
            issues_conn = (
                self._gql(
                    "query($q:String!){issues(filter:{title:{contains:$q}}){nodes{"
                    "id identifier title description state{type} team{id} "
                    "children{nodes{id identifier title description state{type} "
                    "relations{nodes{type relatedIssue{id identifier}}} "
                    "inverseRelations{nodes{type issue{id identifier}}}} "
                    "pageInfo{hasNextPage endCursor}}} "
                    "pageInfo{hasNextPage endCursor}}}",
                    {"q": sb},
                ).get("issues")
                or {}
            )
            found = [
                n
                for n in (issues_conn.get("nodes") or ())
                if isinstance(n, Mapping)
                and str((n.get("state") or {}).get("type") or "").lower() != "canceled"
            ]
            parent = next(
                (n for n in found if _tracker_hit(n, "description", pm, sb, par=True)),
                None,
            )
            team_id = (parent.get("team") or {}).get("id") if parent else None
            if not parent:
                teams = _nodes(self._gql("query{teams{nodes{id key}}}"), "teams")
                if not teams:
                    raise LinearInfraError("no team")
                team = next(
                    (t for t in teams if str(t.get("key") or "").upper() == default_team),
                    teams[0],
                )
                team_id = team["id"]
                parent = create_issue(
                    teamId=team_id, title=f"[{sb}] Plan", description=f"{pm}\n{sb}"
                )
            pid = str(parent["identifier"])
            pu = str(parent["id"])
            if len(plan) <= 3:
                existing_desc = str(parent.get("description") or "")
                new_desc = _merge_checklist_description(
                    existing_desc, pm, sb, pid, plan
                )
                if new_desc != existing_desc:
                    self._gql(
                        "mutation($id:String!,$d:String!){issueUpdate(id:$id,input:{description:$d}){success}}",
                        {"id": pu, "d": new_desc},
                    )
                return {
                    "parent_id": pid,
                    "slice_tickets": {str(t["task_id"]): pid for t in plan},
                    "mode": "checklist",
                }
            existing = self._collect_children(parent, pu)
            existing_blocks: set[tuple[str, str]] = set()
            for child_node in existing:
                cid = str(child_node.get("id") or "")
                for rel in _nodes(child_node, "relations"):
                    if str(rel.get("type") or "").lower() == "blocks":
                        target_id = str((rel.get("relatedIssue") or {}).get("id") or "")
                        if cid and target_id:
                            existing_blocks.add((cid, target_id))
                for inv in _nodes(child_node, "inverseRelations"):
                    if str(inv.get("type") or "").lower() == "blocks":
                        source_id = str((inv.get("issue") or {}).get("id") or "")
                        if source_id and cid:
                            existing_blocks.add((source_id, cid))

            uuids: dict[str, str] = {}
            ids: dict[str, str] = {}
            for task in plan:
                tid = str(task["task_id"])
                cm = f"<!-- task:{pid}:{tid} -->"
                child = next(
                    (
                        c
                        for c in existing
                        if _tracker_hit(c, "description", cm, f"Part of {pid}", tid)
                    ),
                    None,
                ) or create_issue(
                    teamId=team_id,
                    parentId=pu,
                    title=f"[{tid}] {task['title']}",
                    description=f"{cm}\nPart of {pid}\n{tid}",
                )
                uuids[tid] = str(child["id"])
                ids[tid] = str(child["identifier"])
            for task in plan:
                tid = str(task["task_id"])
                for dep in task.get("depends_on") or ():
                    if dep in uuids:
                        pair = (uuids[dep], uuids[tid])
                        if pair not in existing_blocks:
                            self._gql(
                                "mutation($i:IssueRelationCreateInput!){issueRelationCreate(input:$i){success}}",
                                {
                                    "i": {
                                        "type": "blocks",
                                        "issueId": pair[0],
                                        "relatedIssueId": pair[1],
                                    }
                                },
                            )
                            existing_blocks.add(pair)
            return {"parent_id": pid, "slice_tickets": ids, "mode": "sub_issues"}
        except (LinearInfraError, OSError) as exc:
            raise blocked_infra_error(str(exc)) from exc


def main(argv: list[str] | None = None) -> int:
    return run_cli(LinearApp, "delivery-gate linear tracker app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
