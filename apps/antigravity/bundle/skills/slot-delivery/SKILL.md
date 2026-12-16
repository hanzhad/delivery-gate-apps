---
name: slot-delivery
description: >-
  Deliver code, tests, commits, and pull requests inside isolated workspaces
  and merge through `delivery-gate`. Use whenever a task modifies tracked
  files, runs tests, opens a pull request, or merges changes in any
  repository.
---

# Isolated Workspace Delivery (`delivery-gate` + `swarm` / `run_workflow`)

Execute all tracked file edits, test runs, commits, pushes, and pull requests inside your configured isolated workspace.

## 1. Check `.delivery-gate/config.json` First

Inspect `<project_root>/.delivery-gate/config.json` with `gate_config_get` (`delivery-gate-ro`) before starting work or dispatching workers.

- **Two-layer guard:** The `guard` hook always runs Layer A (generic secrets, `~/.gemini/config/plugins/delivery-gate/**`, `$DELIVERY_GATE_HOME/**` write denial, trust-CLI confirmations, and `swarm` `inherit`). Presence of `.delivery-gate/config.json` enables Layer B (coordinator barrier, forge guard rules, `gate_merge` checks, repository perimeter).
- **Missing config:** Stop immediately and ask the owner to onboard the repository (`project-onboarding` skill).
- **Direct edits:** Never modify `.delivery-gate/config.json` with file-write tools; use `gate_config_set` (`delivery-gate-rw`) or `delivery-gate config set`.
- **CLI inspection:** Run `delivery-gate config get --resolved` for merged `presets[]`, `delivery-gate app list` for installed apps, and `delivery-gate diff-check` for diff budgets.

## 2. Coordinate Workers via `swarm` (`inherit`) and `run_workflow`

Pass only a boundary contract (`problem`, `boundaries`, `acceptance_criteria`) when delegating work.

- **Workspace inheritance:** Dispatch workers on `swarm` with `workspace: "inherit"` only (`share` and `branch` are blocked).
- **Staging flow:** For multi-slice features, initialize a staging ledger with `delivery-gate staging init feat/<slug> --repo <owner>/<repo>`.
- **Child and rollup merges:** Merge child PRs via `gate_merge` or `delivery-gate <PR> --repo <owner>/<repo> --staging-base feat/<slug> --merge`. Merge the final rollup PR via `gate_merge` or `delivery-gate --merge`.
- **Diff budget:** Keep each slice within `gates.size` (`prod <= 600` lines / `24576` bytes, `test <= 1500` lines / `61440` bytes). Verify size with `delivery-gate diff-check`.

## 3. Stage `hooks[]`

Configure typed `hooks[]` (`version: 2`) in `.delivery-gate/config.json` using installed app actions across the 9 canonical stages: `acquire`, `test_writer`, `implement`, `open_pr`, `fix`, `triage`, `release`, `gate_evaluate`, and `merge`.

- **Execution modes:** `sync` hooks block transitions and park the workspace on failure or timeout. `async` hooks run with bounded timeouts and deterministic cleanup.
- **Read-only & watch purity:** Single `delivery-gate <PR>` (`pr_gate_status`) calls suppress `async` and mutating hooks. Watch ticks suppress `gate_evaluate` hooks until a settled non-drift verdict.

## 4. Pure Gate MCP Surface, `confirm_owner`, Local Sync, and `Stop` Hook

- **5-tool MCP surface:** Use `delivery-gate-ro` (`pr_gate_status`, `gate_config_get`) and `delivery-gate-rw` (`gate_merge`, `gate_config_set`, `gate_override_set`).
- **Owner confirmation:** On `NEEDS_OWNER`, ask the owner first. Then call `gate_merge` with `confirm_owner: true` from the coordinator session. The guard triggers `force_ask` and scopes the one-time override to `(repo, pr, head_sha, session)`.
- **Post-merge local sync:** `gate_merge` runs `git pull --ff-only` on clean default-branch host checkouts and reports any `sync_warning` without failing the merge.
- **`Stop` hook:** Park or release active workspaces before stopping. Otherwise the `guard` hook returns `decision: "continue"` up to three times per head SHA.

## 5. `delivery-gate` Exit Outcomes

- `0|OK`: Ready to merge via `gate_merge` or `delivery-gate <PR> --repo <owner>/<repo> --merge`.
- `2|WAIT_*`: CI or reviewers are still running; continue `delivery-gate --watch`.
- `3|FIX_*`: CI failure, conflict, or review finding; fix in the workspace and push.
- `4|NEEDS_META`: Missing required CI or lint check; park the workspace and report to the owner.
- `5|NEEDS_OWNER`: Protected path or owner approval gate; confirm with the owner before `gate_merge` (`confirm_owner: true`), or release.
- `5|PR_TOO_LARGE` / `5|CIRCUIT_BREAKER` / `7|BLOCKED_INFRA`: Park the workspace and surface the exact reason to the owner.
- `6|HEAD_DRIFTED`: Pull request head SHA changed since evaluation; re-evaluate before merging.
