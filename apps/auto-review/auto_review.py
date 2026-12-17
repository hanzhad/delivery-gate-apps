"""Pure stdlib AutoReview ReviewerPort app (api_version: 1)."""

from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence

_ROOT = Path(__file__).resolve().parents[2]
if (_ROOT / "shared").is_dir() and str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

from shared.dg_proto import StdioApp, run_cli  # noqa: E402

MK_RE = re.compile(r"<!--\s*auto-review:\s*(\{.*?\})\s*-->", re.DOTALL)
LEGACY_MARKER = "Automated review. Not an approval."


@dataclass(frozen=True)
class ExecResult:
    exit_code: int
    stdout: str
    stderr: str


Runner = Callable[[Sequence[str]], ExecResult]


def run_cmd(cmd: Sequence[str]) -> ExecResult:
    proc = subprocess.run(
        list(cmd),
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )
    return ExecResult(proc.returncode, proc.stdout, proc.stderr)


def _sha_hit(sha: str, head: str) -> bool:
    return bool(sha and len(sha) >= 7 and (head.startswith(sha) or sha.startswith(head)))


def _ts_key(raw: str) -> tuple[int, float]:
    s = raw.strip()
    if not s:
        return (0, 0.0)
    try:
        dt = datetime.fromisoformat(s[:-1] + "+00:00" if s.endswith(("Z", "z")) else s)
        return (1, (dt if dt.tzinfo else dt.replace(tzinfo=timezone.utc)).timestamp())
    except ValueError:
        return (0, 0.0)


def _lw(val: Any) -> str:
    return str(val or "").lower()


def _trusted_set(opts: Mapping[str, Any]) -> set[str]:
    raw = opts.get("trusted_logins") or opts.get("trusted_authors") or opts.get("author")
    items = [raw] if isinstance(raw, str) else (raw or ())
    return {s for x in items if (s := _lw(x).strip())}


def _is_windows() -> bool:
    return os.name == "nt"


def _is_self_binary(candidate: str) -> bool:
    try:
        cand = os.path.normcase(str(Path(candidate).resolve()))
    except OSError:
        return False
    for raw in (sys.executable, sys.argv[0] if sys.argv else ""):
        if not raw:
            continue
        try:
            if cand == os.path.normcase(str(Path(raw).resolve())):
                return True
        except OSError:
            continue
    return False


def _which_auto_review() -> str | None:
    is_win = _is_windows()
    if not is_win:
        found = shutil.which("auto-review")
        if found and not _is_self_binary(found):
            return found
        if not found:
            return None
    # On Windows, skip bare shutil.which because it checks cwd first.
    # Search PATH entries explicitly, excluding empty entries, '.', and self-matches.
    path_env = os.environ.get("PATH", "")
    if not path_env:
        return None
    exts = (
        [e.lower() for e in os.environ.get("PATHEXT", ".COM;.EXE;.BAT;.CMD").split(";") if e]
        if is_win
        else [""]
    )
    for raw_dir in path_env.split(os.pathsep):
        entry = raw_dir.strip().strip('"')
        if not entry or entry in (".", os.curdir):
            continue
        base = Path(entry)
        if not base.is_dir():
            continue
        names = ["auto-review"] + [f"auto-review{ext}" for ext in exts if ext]
        for name in names:
            cand = base / name
            if cand.is_file() and os.access(cand, os.X_OK) and not _is_self_binary(str(cand)):
                return str(cand)
    return None


class AutoReviewApp(StdioApp):
    name = "auto-review"
    version = "0.3.0"
    provides = ("reviewer",)
    counts_toward_breaker = True

    def __init__(
        self,
        *,
        runner: Runner | None = None,
        projects_file: Path | None = None,
        ssh_target: str | None = None,
    ) -> None:
        super().__init__()
        self._runner: Runner = runner or run_cmd
        self._default_runner = runner is None or runner is run_cmd
        self._projects_file = projects_file
        self._default_ssh = str(ssh_target).strip() if ssh_target is not None else ""
        self._default_opts: dict[str, Any] = {}
        self._default_repo = ""

        self.register("reviewer.health", self.health)
        self.register("reviewer.evaluate", self.evaluate)
        self.register("reviewer.format_rollup_bypass_marker", self.format_rollup_bypass_marker)

    def on_initialize(self, params: dict[str, Any]) -> None:
        super().on_initialize(params)
        self._default_repo = str(self.config.get("repo") or "")
        opts = self.config.get("options")
        self._default_opts = dict(opts) if isinstance(opts, Mapping) else {}
        if not self._default_ssh and self._default_opts.get("ssh_target") is not None:
            self._default_ssh = str(self._default_opts.get("ssh_target") or "").strip()

    def _merge_opts(self, ctx: Mapping[str, Any]) -> dict[str, Any]:
        opts = dict(self._default_opts)
        if isinstance(ctx.get("options"), Mapping):
            opts.update(ctx["options"])
        gates = ctx.get("gates")
        if isinstance(gates, Mapping):
            for rev in gates.get("reviewers") or ():
                if isinstance(rev, Mapping) and str(rev.get("kind") or "") == "auto-review":
                    for k, v in rev.items():
                        if k != "kind":
                            opts.setdefault(k, v)
        return opts

    def _cmd(self, sub: str, opts: Mapping[str, Any], _ctx: Mapping[str, Any] | None = None) -> list[str]:
        env_tg = self.env.get("AUTO_REVIEW_SSH_TARGET") or os.environ.get("AUTO_REVIEW_SSH_TARGET") or ""
        tg = str(opts.get("ssh_target") or self._default_ssh or env_tg).strip()
        local_bin = _which_auto_review()
        if not tg and self._default_runner and _is_windows() and local_bin is None and shutil.which("wsl.exe"):
            tg = "wsl"
        if tg.lower() == "wsl":
            return ["wsl.exe", "--", "bash", "-lc", f"auto-review {sub} --json"]
        if tg and tg.lower() != "local":
            return ["ssh", "-T", tg, f"auto-review {sub} --json"]
        return [local_bin or "auto-review", sub, "--json"]

    def _read_registry(self, opts: Mapping[str, Any], ctx: Mapping[str, Any]) -> Any:
        pf = self._projects_file or (
            Path(p) if (p := os.environ.get("AUTO_REVIEW_PROJECTS_FILE", "").strip()) else None
        )
        if pf and pf.is_file():
            return json.loads(pf.read_text(encoding="utf-8"))
        res = self._runner(self._cmd("list", opts, ctx))
        if res.exit_code:
            raise RuntimeError(res.stderr or "list")
        return json.loads(res.stdout)

    def health(self, params: dict[str, Any]) -> dict[str, Any]:
        ctx = params.get("context") if isinstance(params.get("context"), Mapping) else params
        repo = str(ctx.get("repo") or self._default_repo or "")
        opts = self._merge_opts(ctx)
        default_health = {"registered": False, "enabled": False, "paused": False}
        try:
            data = self._read_registry(opts, ctx)
        except (OSError, RuntimeError, ValueError):
            return {"auto_review": default_health}
        rl = repo.lower()
        ent = data.get("projects", data) if isinstance(data, Mapping) else data
        hit = None
        if isinstance(ent, Mapping):
            hit = next(
                (v for k, v in ent.items() if str(k).lower() == rl and isinstance(v, Mapping)),
                None,
            )
        elif isinstance(ent, Sequence) and not isinstance(ent, (str, bytes)):
            hit = next(
                (e for e in ent if isinstance(e, Mapping) and _lw(e.get("repo")) == rl),
                None,
            )
        if hit is None:
            return {"auto_review": default_health}
        return {
            "auto_review": {
                "registered": True,
                "enabled": bool(hit.get("enabled", True)),
                "paused": bool(hit.get("paused", False)),
            }
        }

    def evaluate(self, params: dict[str, Any]) -> dict[str, Any]:
        pr = params.get("pr")
        if not isinstance(pr, Mapping):
            raise ValueError("missing pr")
        ctx = params.get("context")
        ctx_map = ctx if isinstance(ctx, Mapping) else {}
        repo = str(ctx_map.get("repo") or pr.get("repo") or self._default_repo)
        opts = self._merge_opts(ctx_map)
        h = self.health({**ctx_map, "repo": repo, "options": opts})
        ar = h["auto_review"]

        def blocked(msg: str) -> dict[str, Any]:
            return {
                "status": "BLOCKED_INFRA",
                "reason": msg,
                "finding_commits": [],
                "health": h,
            }

        if not (ar["registered"] and ar["enabled"] and not ar["paused"]):
            return blocked("unavailable")
        try:
            res = self._runner(self._cmd("status", opts, ctx_map))
            if res.exit_code:
                return blocked(res.stderr or "status")
            st = json.loads(res.stdout)
        except (OSError, ValueError) as exc:
            return blocked(str(exc))

        rp = repo.lower()
        owner = rp.split("/", 1)[0] if rp else ""
        repo_slug = rp.replace("/", "-") if rp else ""
        for tok in st.get("tokens") or ():
            if not isinstance(tok, Mapping):
                continue
            nm = _lw(tok.get("name"))
            tok_repo = _lw(tok.get("repo"))
            pb = str(tok.get("problem") or "").strip()
            if not pb:
                continue
            repo_match = bool(
                (tok_repo and tok_repo == rp)
                or (repo_slug and repo_slug in nm)
                or (owner and (f"-{owner}." in nm or nm.endswith(f"-{owner}") or nm.startswith(f"{owner}.") or nm == owner))
            )
            if repo_match or pb == "short":
                return blocked(f"{nm}:{pb}")

        harnesses = st.get("harnesses") or {}
        act = opts.get("harness") or st.get("active_harness")
        targets = (
            {act: harnesses[act]}
            if isinstance(harnesses, Mapping) and act and act in harnesses
            else (harnesses if isinstance(harnesses, Mapping) else {})
        )
        for hn, info in targets.items():
            if isinstance(info, Mapping) and _lw(info.get("state")) == "fault":
                return blocked(f"{hn}:fault")

        head = str(ctx_map.get("head_sha") or pr.get("head_sha") or "").lower()
        allow_skipped_low_risk = bool(opts.get("allow_skipped_low_risk", False))
        trusted = _trusted_set(opts)
        pr_author = _lw(pr.get("author")).strip()

        def _is_trusted(entry: Mapping[str, Any]) -> bool:
            login = _lw(entry.get("author")).strip()
            if not login:
                return False
            if trusted:
                return login in trusted
            is_bot = bool(entry.get("is_bot", False)) or login.endswith("[bot]")
            return is_bot and (not pr_author or login != pr_author)

        items: list[tuple[str, str, str, str]] = []
        for rv in pr.get("reviews") or ():
            if not isinstance(rv, Mapping):
                continue
            state_up = str(rv.get("state") or "").upper()
            if _is_trusted(rv) and state_up != "DISMISSED":
                items.append((
                    str(rv.get("submitted_at") or ""),
                    str(rv.get("body") or ""),
                    str(rv.get("commit_oid") or ""),
                    state_up,
                ))
        for cm in pr.get("comments") or ():
            if not isinstance(cm, Mapping):
                continue
            if _is_trusted(cm):
                items.append((
                    str(cm.get("created_at") or ""),
                    str(cm.get("body") or ""),
                    "",
                    "",
                ))

        finding_commits: set[str] = set()
        latest: str | None = None
        for _, body, oid, rstate in sorted(items, key=lambda x: _ts_key(x[0])):
            m = MK_RE.search(body)
            data: Mapping[str, Any] = {}
            if m:
                try:
                    parsed = json.loads(m.group(1))
                    if isinstance(parsed, Mapping):
                        data = parsed
                    else:
                        m = None
                except ValueError:
                    m = None
            sha = _lw(data.get("sha") or oid)
            verdict = (
                _lw(data.get("verdict"))
                if m
                else ("findings" if rstate == "CHANGES_REQUESTED" and LEGACY_MARKER in body else "")
            )
            if (verdict == "findings" or (rstate == "CHANGES_REQUESTED" and m)) and sha:
                finding_commits.add(sha)
            if verdict and _sha_hit(sha, head):
                latest = verdict

        verdict_map = {
            "clean": "CLEAN",
            "skipped_low_risk": "CLEAN" if allow_skipped_low_risk else "NEEDS_OWNER",
            "findings": "FINDINGS",
            "refused_size": "REFUSED_SIZE",
        }
        return {
            "status": verdict_map.get(latest or "", "WAIT"),
            "reason": latest or "awaiting",
            "finding_commits": sorted(finding_commits),
            "health": h,
        }

    def format_rollup_bypass_marker(self, params: dict[str, Any]) -> dict[str, Any]:
        head_sha = str(params["head_sha"])
        slice_count = int(params["slice_count"])
        marker = (
            f'<!-- auto-review: {{"sha":"{head_sha}","verdict":"clean",'
            f'"source":"pr-gate-rollup","slices":{slice_count}}} -->'
        )
        return {"marker": marker}


def main(argv: list[str] | None = None) -> int:
    return run_cli(AutoReviewApp, "delivery-gate auto-review reviewer app", argv)


if __name__ == "__main__":
    raise SystemExit(main())
