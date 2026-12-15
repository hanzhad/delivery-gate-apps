"""Linear TrackerPort app (api_version: 1)."""

from __future__ import annotations

import json
import os
import re
import sys
import urllib.request
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

KEY_RE = re.compile(r"\b([A-Z][A-Z0-9]+-\d+)\b")
LINEAR_GRAPHQL_URL = "https://api.linear.app/graphql"
Transport = Callable[[str, Mapping[str, Any]], Mapping[str, Any]]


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


class LinearApp(StdioApp):
    name = "linear"
    version = "0.1.0"
    provides = ("tracker",)

    def __init__(self, *, transport: Transport | None = None) -> None:
        super().__init__()
        self._transport = transport
        self._teams: set[str] = {"*"}
        self._default_team = ""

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
        api_key = os.environ.get("LINEAR_API_KEY", "").strip()
        if not api_key:
            raise RuntimeError("LINEAR_API_KEY")
        req = urllib.request.Request(
            LINEAR_GRAPHQL_URL,
            json.dumps({"query": query, "variables": dict(variables or {})}).encode(
                "utf-8"
            ),
            {"Authorization": api_key, "Content-Type": "application/json"},
            method="POST",
        )
        with urllib.request.urlopen(req, timeout=20) as resp:
            data = json.loads(resp.read().decode("utf-8"))
        if data.get("errors"):
            first = data["errors"][0]
            msg = first.get("message") if isinstance(first, Mapping) else None
            raise RuntimeError(str(msg or data["errors"]))
        return data.get("data") or {}

    def extract_refs(self, params: dict[str, Any]) -> dict[str, Any]:
        text = str(params.get("text") or "")
        teams, _ = self._effective_teams(params)
        keys = dict.fromkeys(m.group(1) for m in KEY_RE.finditer(text))
        refs = [
            {"tracker_kind": "linear", "key": k, "raw": k}
            for k in keys
            if "*" in teams or k.split("-", 1)[0] in teams
        ]
        return {"refs": refs}

    def validate_open(self, params: dict[str, Any]) -> dict[str, Any]:
        raw_ref = params.get("ref")
        key = (
            str(raw_ref.get("key") or "")
            if isinstance(raw_ref, Mapping)
            else str(params.get("key") or "")
        )
        try:
            data = self._gql(
                "query($id:String!){issue(id:$id){id identifier state{name type}}}",
                {"id": key},
            )
            issue = data.get("issue")
            if not issue:
                return {"valid": False, "state": "not_found", "error": "missing"}
            st = issue.get("state") or {}
            st_type = str(st.get("type") or "").lower()
            st_name = str(st.get("name") or "")
            ok = st_type not in ("completed", "canceled")
            return {
                "valid": ok,
                "state": st_name or st_type,
                "error": None if ok else f"state:{st_name or st_type}",
            }
        except (OSError, RuntimeError, ValueError) as exc:
            return {"valid": False, "state": "error", "error": str(exc)}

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

        found = [
            n
            for n in _nodes(
                self._gql(
                    "query($q:String!){issues(filter:{title:{contains:$q}}){nodes{id identifier title description state{type} team{id} children{nodes{id identifier title description}}}}}",
                    {"q": sb},
                ),
                "issues",
            )
            if str((n.get("state") or {}).get("type") or "").lower() != "canceled"
        ]
        parent = next(
            (n for n in found if _tracker_hit(n, "description", pm, sb, par=True)),
            None,
        )
        team_id = (parent.get("team") or {}).get("id") if parent else None
        if not parent:
            teams = _nodes(self._gql("query{teams{nodes{id key}}}"), "teams")
            if not teams:
                raise RuntimeError("no team")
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
        if len(plan) == 1:
            return {
                "parent_id": pid,
                "slice_tickets": {str(plan[0]["task_id"]): pid},
                "mode": "checklist",
            }
        if len(plan) <= 3:
            checklist = "\n".join(
                f"- [ ] {t['task_id']}: {t['title']} (Part of {pid})" for t in plan
            )
            self._gql(
                "mutation($id:String!,$d:String!){issueUpdate(id:$id,input:{description:$d}){success}}",
                {"id": pu, "d": f"{pm}\n{sb}\n{checklist}"},
            )
            return {
                "parent_id": pid,
                "slice_tickets": {str(t["task_id"]): pid for t in plan},
                "mode": "checklist",
            }
        existing = _nodes(parent, "children")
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
                    self._gql(
                        "mutation($i:IssueRelationCreateInput!){issueRelationCreate(input:$i){success}}",
                        {
                            "i": {
                                "type": "blocks",
                                "issueId": uuids[dep],
                                "relatedIssueId": uuids[tid],
                            }
                        },
                    )
        return {"parent_id": pid, "slice_tickets": ids, "mode": "sub_issues"}


def main(argv: list[str] | None = None) -> int:
    return run_cli(LinearApp, "delivery-gate linear tracker app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
