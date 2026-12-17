"""Linear TrackerPort app (api_version: 1)."""

from __future__ import annotations

import json
import os
import re
import sys
import urllib.error
import urllib.request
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
STRICT_KEY_RE = re.compile(r"\b([A-Z][A-Z0-9]+-\d+)\b")
KEY_RE = re.compile(
    r"\b(?!(?:"
    + "|".join(_IGNORED_KEY_PREFIXES)
    + r")-\d+\b)([A-Z][A-Z0-9]+-\d+)\b"
)
_CHECKLIST_LINE_RE = re.compile(r"^- \[( |x|X)\]\s+([^\s:]+):\s*(.*)$")
LINEAR_GRAPHQL_URL = "https://api.linear.app/graphql"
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


class LinearApp(StdioApp):
    name = "linear"
    version = "0.3.0"
    provides = ("tracker",)
    capabilities = ("plan_sync",)

    def __init__(self, *, transport: Transport | None = None) -> None:
        super().__init__()
        self._transport = transport
        self._teams: set[str] = {"*"}
        self._default_team = ""

        self.register("tracker.health", self.health)
        self.register("tracker.extract_refs", self.extract_refs)
        self.register("tracker.validate_open", self.validate_open)
        self.register("tracker.ensure_plan_tickets", self.ensure_plan_tickets)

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
        keys = dict.fromkeys(m.group(1) for m in STRICT_KEY_RE.finditer(text))
        refs = []
        for k in keys:
            prefix = k.split("-", 1)[0]
            if prefix in teams or ("*" in teams and prefix not in _IGNORED_KEY_PREFIXES):
                refs.append({"tracker_kind": "linear", "key": k, "raw": k})
        return {"refs": refs}

    def validate_open(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_ref = params.get("ref")
        key = (
            str(raw_ref.get("key") or "")
            if isinstance(raw_ref, Mapping)
            else str(params.get("key") or "")
        ).strip()
        if not STRICT_KEY_RE.fullmatch(key):
            return {
                "valid": False,
                "status": "INVALID",
                "state": "invalid",
                "error": "invalid issue key",
            }
        teams, _ = self._effective_teams(params)
        team_prefix = key.split("-", 1)[0]
        if "*" not in teams and team_prefix not in teams:
            return {
                "valid": False,
                "status": "INVALID",
                "state": "out_of_scope",
                "error": f"team {team_prefix} not in allowed teams",
            }
        try:
            data = self._gql(
                "query($id:String!){issue(id:$id){id identifier state{name type}}}",
                {"id": key},
            )
            issue = data.get("issue")
            if not issue:
                return {
                    "valid": False,
                    "status": "INVALID",
                    "state": "not_found",
                    "error": "missing",
                }
            st = issue.get("state") or {}
            st_type = str(st.get("type") or "").lower()
            st_name = str(st.get("name") or "")
            ok = st_type not in ("completed", "canceled")
            return {
                "valid": ok,
                "status": "VALID" if ok else "INVALID",
                "state": st_name or st_type,
                "error": None if ok else f"state:{st_name or st_type}",
            }
        except LinearNotFoundError as exc:
            return {
                "valid": False,
                "status": "INVALID",
                "state": "not_found",
                "error": str(exc),
            }
        except (LinearInfraError, OSError, RuntimeError, ValueError) as exc:
            return {
                "valid": False,
                "status": "BLOCKED_INFRA",
                "state": "error",
                "error": str(exc),
            }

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
