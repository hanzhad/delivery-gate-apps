# antigravity

`antigravity` installs the Antigravity IDE plugin bundle, projects per-project rules, and provides the standalone `guard` hook binary.

## Provides

- `harness`: `harness.install`, `harness.check`, `harness.uninstall`, `harness.sync_rules`.
- `guard`: standalone `guard` binary (`PreToolUse` + `Stop`) and `guard.eval`.

## Prerequisites

- `delivery-gate` binary installed under `$DELIVERY_GATE_HOME/bin`.
- Python 3.10+ (when running from source) or the standalone archive containing `antigravity`, `guard`, and `bundle/`.

## Bundle Contents and Rule Projection

- `plugin.json`, `assets/logo.svg`, `rules/AGENTS.md`
- `mcp_config.json` (rendered to `<delivery_gate_bin> mcp --mode ro|rw`)
- `hooks.json` (rendered to the compiled `guard` binary without Python)
- `skills/project-onboarding/SKILL.md`, `skills/slot-delivery/SKILL.md`
- `harness.install` prunes legacy `core/`, `adapters/`, `hooks/`, `mcp/`, and legacy slot-delivery script files.
- `harness.sync_rules` writes `<project>/.agents/rules/dg-<app>.md` (`trigger: always_on`) and `<project>/.agents/skills/dg-<app>/SKILL.md` with `<!-- delivery-gate:managed app=<app> -->`, refusing symlinks and unmanaged files.

## Layer A and Layer B Guard

- **Layer A (always active):** Protects generic secrets (`~/.ssh/**`, `.env*`, `*.pem`, `*.key`), `~/.gemini/config/plugins/delivery-gate/**` writes, trust-mutating `delivery-gate` CLI commands (`force_ask`), and `swarm` `workspace: "inherit"`. Enforces `$DELIVERY_GATE_HOME/**` and `$PR_GATE_STATE_DIR/**` writes when no project `.delivery-gate/config.json` exists.
- **Layer B and `Stop`:** Delegates to `<delivery_gate_bin> guard check|stop --stdin-json --json` when `.delivery-gate/config.json` exists, including `writable_roots` enforcement and actionable `TAMPER_DETECTED` / `BLOCKED_INFRA` recovery hints.

## Run Locally

1. Start the stdio harness loop from the repository root.

```sh
python3 apps/antigravity/antigravity_app.py --stdio
```

2. Send `initialize`, `harness.install`, `harness.check`, `harness.uninstall`, `harness.sync_rules`, or `guard.eval` NDJSON frames on `stdin`.
