"""Pure stdlib task-spec ReviewerPort and Guard app (api_version: 1)."""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path
from typing import Any, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

DEFAULT_REQUIRED_SECTIONS: tuple[str, ...] = ("problem", "boundaries", "acceptance_criteria")

CANONICAL_SYNONYMS: dict[str, tuple[str, ...]] = {
    "problem": ("problem", "goal", "problem statement", "проблема", "назначение"),
    "boundaries": ("boundaries", "non goals", "ограничения"),
    "acceptance_criteria": ("acceptance criteria", "критерии приемки", "критерии приёмки"),
}

INHERITABLE_SECTIONS = frozenset(("problem", "boundaries"))
_PLACEHOLDERS = frozenset(("tbd", "todo", "n/a", "tba", "fixme", "...", "\u2026"))
_PUNCT_ONLY_RE = re.compile(r"[.\u2026\-_*~]+")
_HTML_COMMENT_RE = re.compile(r"<!--.*?-->", re.DOTALL)
_ATX_RE = re.compile(r"^\s{0,3}#{1,6}\s+(.+?)\s*#*\s*$")
_BOLD_RE = re.compile(r"^\s*\*\*([^*]+?)\*\*\s*:?\s*$")
_COLON_RE = re.compile(r"^\s*([^#*`>\-+][^:\n]{0,80}?):\s*$")
_LIST_ITEM_RE = re.compile(r"^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\](?:\s+|$))?(.*)$")

MUTATING_FILE_TOOLS = frozenset(
    "slot_edit slot_write slot_put write_file edit_file write_to_file "
    "replace_file_content multi_replace_file_content delete_file move_file "
    "create_file notebook_edit".split()
)
_PATH_ARG_KEYS = (
    "TargetFile", "target_file", "AbsolutePath", "Path", "path",
    "file_path", "target_path", "destination", "dest", "source", "src",
    "notebook_path", "remote_path",
)


def _norm_heading(raw: str) -> str:
    return re.sub(r"[\s_-]+", " ", raw.strip().rstrip(":").strip().lower()).strip()


def _canon_id(raw: str) -> str:
    return re.sub(r"[\s_-]+", "_", raw.strip().rstrip(":").strip().lower()).strip("_")


def _strip_fenced_blocks(text: str) -> str:
    out: list[str] = []
    in_fence, fence_len = False, 0
    for line in text.splitlines():
        stripped = line.lstrip()
        if stripped.startswith("```"):
            ticks = len(stripped) - len(stripped.lstrip("`"))
            rest = stripped[ticks:].strip()
            if not in_fence:
                in_fence, fence_len = True, ticks
                continue
            if ticks >= fence_len and not rest:
                in_fence, fence_len = False, 0
                continue
        if not in_fence:
            out.append(line)
    return "\n".join(out)


def _is_placeholder(text: str) -> bool:
    s = text.strip().lower()
    if not s or s in _PLACEHOLDERS or s.rstrip(".:!") in _PLACEHOLDERS:
        return True
    return bool(_PUNCT_ONLY_RE.fullmatch(s))


def _parse_sections(text: str, extra_colon_headings: set[str]) -> dict[str, list[str]]:
    if not text:
        return {}
    cleaned = _HTML_COMMENT_RE.sub("", _strip_fenced_blocks(text))
    sections: dict[str, list[str]] = {}
    current: str | None = None
    for line in cleaned.splitlines():
        matched: str | None = None
        if m := _ATX_RE.match(line):
            matched = _norm_heading(m.group(1))
        elif m := _BOLD_RE.match(line):
            matched = _norm_heading(m.group(1))
        elif not _LIST_ITEM_RE.match(line) and (m := _COLON_RE.match(line)):
            cand = _norm_heading(m.group(1))
            if cand in extra_colon_headings:
                matched = cand
        if matched:
            current = matched
            sections.setdefault(current, [])
        elif current is not None:
            sections[current].append(line)
    return sections


def _section_has_valid_content(req_id: str, lines: Sequence[str]) -> bool:
    if req_id == "acceptance_criteria":
        return any(
            (m := _LIST_ITEM_RE.match(ln)) and not _is_placeholder(m.group(1))
            for ln in lines
        )
    for ln in lines:
        m = _LIST_ITEM_RE.match(ln)
        if not _is_placeholder(m.group(1) if m else ln):
            return True
    return False


def _known_colon_headings(required_sections: Sequence[str]) -> set[str]:
    known = {syn for syns in CANONICAL_SYNONYMS.values() for syn in syns}
    for req in required_sections:
        if norm := _norm_heading(req):
            known.add(norm)
    return known


def _satisfies_section(req: str, sections: Mapping[str, Sequence[str]]) -> bool:
    req_id = _canon_id(req)
    candidates = CANONICAL_SYNONYMS.get(req_id, (_norm_heading(req),))
    return any(
        key in sections and _section_has_valid_content(req_id, sections[key])
        for key in candidates
    )


def missing_sections_in_text(
    text: str, required_sections: Sequence[str] = DEFAULT_REQUIRED_SECTIONS
) -> list[str]:
    sections = _parse_sections(text, _known_colon_headings(required_sections))
    return [req for req in required_sections if not _satisfies_section(req, sections)]


def missing_sections_for_ticket(
    ticket: Mapping[str, Any],
    required_sections: Sequence[str] = DEFAULT_REQUIRED_SECTIONS,
    *,
    inherit_from_epic: bool = True,
) -> list[str]:
    known = _known_colon_headings(required_sections)
    ticket_secs = _parse_sections(str(ticket.get("body") or ""), known)
    parent = ticket.get("parent")
    parent_secs: dict[str, list[str]] = {}
    if inherit_from_epic and isinstance(parent, Mapping):
        if parent_body := str(parent.get("body") or ""):
            parent_secs = _parse_sections(parent_body, known)

    missing: list[str] = []
    for req in required_sections:
        if _satisfies_section(req, ticket_secs):
            continue
        if (
            inherit_from_epic
            and parent_secs
            and _canon_id(req) in INHERITABLE_SECTIONS
            and _satisfies_section(req, parent_secs)
        ):
            continue
        missing.append(req)
    return missing


def _unwrap_tool_call(tool_name: str, args: Any) -> tuple[str, Any]:
    tn = tool_name.strip().rsplit(":", 1)[-1].rsplit("__", 1)[-1]
    cur_args = args
    if tn == "call_mcp_tool" and isinstance(cur_args, Mapping):
        inner = str(
            cur_args.get("ToolName") or cur_args.get("tool_name") or cur_args.get("name") or ""
        ).strip()
        if inner:
            tn = inner.rsplit(":", 1)[-1].rsplit("__", 1)[-1]
        ra = cur_args.get("Arguments") if "Arguments" in cur_args else cur_args.get("arguments")
        if isinstance(ra, str):
            try:
                ra = json.loads(ra)
            except ValueError:
                ra = {}
        cur_args = ra
    if tn.startswith("mcp_"):
        for known in sorted((*MUTATING_FILE_TOOLS, "swarm", "invoke_subagent"), key=len, reverse=True):
            if tn.endswith("_" + known):
                tn = known
                break
        else:
            parts = tn.split("_", 2)
            if len(parts) == 3 and parts[2]:
                tn = parts[2]
    return tn, cur_args


def _extract_file_paths(tokens: Sequence[str], args: Any) -> list[str]:
    if isinstance(args, Mapping):
        out = [str(v).strip() for k in _PATH_ARG_KEYS if isinstance(v := args.get(k), str) and v.strip()]
        raw_paths = args.get("paths")
        if isinstance(raw_paths, Sequence) and not isinstance(raw_paths, (str, bytes)):
            out.extend(x.strip() for x in raw_paths if isinstance(x, str) and x.strip())
        return out
    return [t.strip() for t in tokens if isinstance(t, str) and t.strip() and not t.strip().startswith("-")]


def _guard_allow(reason: str = "") -> dict[str, Any]:
    return {"decision": {"action": "allow", **({"reason": reason} if reason else {})}}


def _guard_deny(reason: str) -> dict[str, Any]:
    return {"decision": {"action": "deny", "reason": reason}}


def _resolve_options(
    default_opts: Mapping[str, Any], ctx_map: Mapping[str, Any], params: Mapping[str, Any]
) -> tuple[tuple[str, ...], bool, bool, bool]:
    ctx_opts = ctx_map.get("options") if isinstance(ctx_map.get("options"), Mapping) else {}
    param_opts = params.get("options") if isinstance(params.get("options"), Mapping) else {}
    opts = {**default_opts, **ctx_opts, **param_opts}
    raw_req = opts.get("required_sections")
    req_secs = DEFAULT_REQUIRED_SECTIONS
    if isinstance(raw_req, Sequence) and not isinstance(raw_req, (str, bytes)) and raw_req:
        cleaned = tuple(str(x).strip() for x in raw_req if str(x).strip())
        if cleaned:
            req_secs = cleaned
    flag = lambda k: True if opts.get(k) is None else bool(opts.get(k))
    return req_secs, flag("inherit_from_epic"), flag("enforce_boardless_subagents"), flag("require_pr_spec_when_boardless")


def _is_open_ticket(ticket: Mapping[str, Any]) -> bool:
    return str(ticket.get("state") or "open").strip().lower() != "closed"


def _board_context(ctx_map: Mapping[str, Any]) -> tuple[bool, list[Mapping[str, Any]]]:
    roles = ctx_map.get("active_roles")
    tracker_cfg = roles.get("tracker") if isinstance(roles, Mapping) else None
    tracker_on = isinstance(tracker_cfg, Mapping) and tracker_cfg.get("enabled") is True
    raw_tickets = ctx_map.get("tickets")
    tickets = (
        [t for t in raw_tickets if isinstance(t, Mapping)]
        if isinstance(raw_tickets, Sequence) and not isinstance(raw_tickets, (str, bytes))
        else []
    )
    return tracker_on or bool(tickets), tickets


class TaskSpecApp(StdioApp):
    """Validate task specification sections in board and boardless modes."""

    name = "task-spec"
    version = "0.1.0"
    provides = ("reviewer", "guard")
    counts_toward_breaker = False

    def __init__(self) -> None:
        super().__init__()
        self._default_opts: dict[str, Any] = {}
        self.register("reviewer.health", self.health)
        self.register("reviewer.evaluate", self.evaluate)
        self.register("reviewer.format_rollup_bypass_marker", self.format_rollup_bypass_marker)
        self.register("guard.eval", self.guard_eval)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}

    def health(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"task_spec": {"registered": True, "enabled": True}}

    def format_rollup_bypass_marker(self, _params: dict[str, Any]) -> dict[str, Any]:
        return {"marker": None}

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx_map = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        h = self.health({})
        head_sha = str(ctx_map.get("head_sha") or pr.get("head_sha") or "")
        req_secs, inherit, _enforce_sub, require_pr = _resolve_options(self._default_opts, ctx_map, params)
        board_mode, tickets = _board_context(ctx_map)
        findings = lambda reason: {
            "status": "FINDINGS",
            "reason": reason,
            "finding_commits": [head_sha] if head_sha else [],
            "health": h,
        }

        if board_mode:
            open_tickets = [t for t in tickets if _is_open_ticket(t)]
            if not open_tickets:
                return findings("No open ticket with valid task specification found.")
            failures: list[str] = []
            for t in open_tickets:
                missing = missing_sections_for_ticket(t, req_secs, inherit_from_epic=inherit)
                if not missing:
                    return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}
                failures.append(f"{t.get('key') or 'ticket'}: {', '.join(missing)}")
            return findings(f"Missing required ticket spec sections ({'; '.join(failures)}).")

        if not require_pr:
            return {"status": "CLEAN", "reason": "boardless PR spec check disabled", "finding_commits": [], "health": h}
        missing_pr = missing_sections_in_text(str(pr.get("body") or ""), req_secs)
        if missing_pr:
            return findings(f"PR body missing required spec sections: {', '.join(missing_pr)}.")
        return {"status": "CLEAN", "reason": "ok", "finding_commits": [], "health": h}

    def guard_eval(self, params: dict[str, Any]) -> dict[str, Any]:
        ctx_map = params.get("context") if isinstance(params.get("context"), Mapping) else {}
        req_secs, inherit, enforce_sub, _require_pr = _resolve_options(self._default_opts, ctx_map, params)
        tool_name, args = _unwrap_tool_call(str(params.get("tool_name") or ""), params.get("args"))
        raw_tokens = params.get("tokens")
        tokens = (
            [str(t) for t in raw_tokens]
            if isinstance(raw_tokens, Sequence) and not isinstance(raw_tokens, (str, bytes))
            else []
        )
        board_mode, tickets = _board_context(ctx_map)

        if board_mode:
            if tool_name not in MUTATING_FILE_TOOLS or not _extract_file_paths(tokens, args):
                return _guard_allow()
            open_tickets = [t for t in tickets if _is_open_ticket(t)]
            if not open_tickets:
                return _guard_deny("Board mode requires at least one open ticket with valid task-spec sections.")
            failures: list[str] = []
            for t in open_tickets:
                missing = missing_sections_for_ticket(t, req_secs, inherit_from_epic=inherit)
                if not missing:
                    return _guard_allow("valid open ticket spec")
                failures.append(f"{t.get('key') or 'ticket'}: {', '.join(missing)}")
            return _guard_deny(f"Open ticket missing required spec sections ({'; '.join(failures)}).")

        if not enforce_sub:
            return _guard_allow("boardless subagent enforcement disabled")

        if tool_name == "invoke_subagent" and isinstance(args, Mapping):
            raw_prompt = args.get("Prompt") if args.get("Prompt") is not None else args.get("prompt")
            if missing := missing_sections_in_text(str(raw_prompt or ""), req_secs):
                return _guard_deny(f"Subagent prompt missing required spec sections: {', '.join(missing)}.")
            return _guard_allow("valid subagent spec")

        if tool_name == "swarm" and isinstance(args, Mapping):
            if str(args.get("action") or args.get("Action") or "").strip().lower() != "add":
                return _guard_allow()
            raw_brief = args.get("brief") if args.get("brief") is not None else args.get("Brief")
            if missing := missing_sections_in_text(str(raw_brief or ""), req_secs):
                return _guard_deny(f"Task brief missing required spec sections: {', '.join(missing)}.")
            return _guard_allow("valid task brief spec")

        return _guard_allow()


def main(argv: list[str] | None = None) -> int:
    return run_cli(TaskSpecApp, "delivery-gate task-spec reviewer and guard app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
