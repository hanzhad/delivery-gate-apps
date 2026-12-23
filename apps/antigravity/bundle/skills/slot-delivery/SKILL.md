---
name: slot-delivery
description: >-
  Deliver code, tests, commits, and pull requests inside isolated workspaces
  and merge through `delivery-gate`. Use whenever a task modifies tracked
  files, runs tests, opens a pull request, or merges changes in any
  repository.
---

# Isolated Workspace Delivery

Execute all tracked file edits, test runs, commits, pushes, and pull requests inside your configured isolated workspace.

## 1. Configuration and Inspection

Inspect `.delivery-gate/config.json` on demand with `gate_config_get` or `delivery-gate config get --resolved` when you need active apps or policy details.

- **Missing config:** Ask the owner to onboard the repository (`project-onboarding` skill).
- **Config edits:** Never modify `.delivery-gate/config.json` with file-write tools; use `gate_config_set` or `delivery-gate config set`.
- **Self-discovery:** Run `delivery-gate app list` for installed apps and `delivery-gate diff-check` to check diff budgets.

## 2. Coordinate Workers via `/swarm` (`inherit`) + Slot CLI

Pass only a boundary contract (`problem`, `boundaries`, `acceptance_criteria`) when delegating work.

- **Swarm workflow:** Dispatch parallel workers with `/swarm` using `workspace: "inherit"` and isolate each worker's file edits, tests, commits, and pushes through the configured slot CLI.
- **Forbidden command:** Never use `/teamwork`; it bypasses `delivery-gate` workspace isolation and session lineage tracking.
- **Workspace inheritance:** Always set `workspace: "inherit"` on `swarm` and `invoke_subagent` (`share` and `branch` are blocked).
- **Staging flow:** For multi-slice features, initialize a staging ledger with `delivery-gate staging init feat/<slug> --repo <owner>/<repo>`.
- **Child and rollup merges:** Merge child PRs via `gate_merge` or `delivery-gate <PR> --repo <owner>/<repo> --staging-base feat/<slug> --merge`. Merge the final rollup PR via `gate_merge` or `delivery-gate --merge`.
- **Slice size:** Keep each slice small and verify against configured size limits with `delivery-gate diff-check`.

## 3. Configure `apps` and `hooks` (`version: 3`)

Configure active apps under `apps.<id>` in `.delivery-gate/config.json` (`version: 3`) with optional per-app `hooks[]`, `roles`, and `path_rules`.

- **Execution modes:** `sync` hooks block transitions and park the workspace on failure or timeout. `async` hooks run with bounded timeouts.
- **Read-only purity:** Single `pr_gate_status` calls suppress `async` and mutating hooks. Watch ticks suppress `gate_evaluate` hooks until a settled non-drift verdict.

## 4. Merge Gate and Workspace Lifecycle

- **Owner confirmation:** On `NEEDS_OWNER`, ask the owner first, then call `gate_merge` with `confirm_owner: true`.
- **Post-merge local sync:** `gate_merge` fast-forwards clean default-branch host checkouts automatically and surfaces any `sync_warning`.
- **Open workspaces:** Park or release active workspaces before stopping.

## 5. `delivery-gate` Exit Outcomes

- `0|OK` / `0|READY_NO_MERGE`: Gate passed; merge via `gate_merge` or `delivery-gate <PR> --merge` (when policy allows).
- `2|WAIT_*`: CI or reviewers are still running; continue `delivery-gate --watch`.
- `3|FIX_*`: Fix CI failures, conflicts, or valid review findings in the workspace, then push.
- **Review disputes:** Inspect inline comments, reply with evidence, and post `/re-review` (max 2 per commit SHA).
- **CI infra reruns:** Run `gh run rerun <run_id> --failed` (max 2 per commit SHA), else escalate `BLOCKED_INFRA`.
- `4|NEEDS_META`: Missing required check or metadata; park the workspace and report to the owner.
- `5|NEEDS_OWNER`: Protected path or owner approval gate; confirm with the owner before `gate_merge` (`confirm_owner: true`), or release.
- `5|PR_TOO_LARGE` / `5|CIRCUIT_BREAKER` / `7|BLOCKED_INFRA`: Park the workspace and surface the exact reason and recovery command to the owner.
- `6|HEAD_DRIFTED`: Pull request head SHA changed since evaluation; re-evaluate before merging.
