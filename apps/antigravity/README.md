# antigravity

`antigravity` installs the Antigravity IDE plugin bundle and provides the compiled `guard` hook binary.

## Provides

- `harness`: `harness.install`, `harness.check`, `harness.uninstall`.
- `guard`: standalone `guard` binary (`PreToolUse` + `Stop`) and `guard.eval`.

## Prerequisites

- `delivery-gate` binary installed under `$DELIVERY_GATE_HOME/bin`.
- Python 3.10+ (when running from source) or the standalone archive containing `antigravity`, `guard`, and `bundle/`.

## Bundle Contents

- `plugin.json`, `assets/logo.svg`, `rules/AGENTS.md`
- `mcp_config.json` (rendered to `<delivery_gate_bin> mcp --mode ro|rw`)
- `hooks.json` (rendered to the compiled `guard` binary without Python)
- `skills/project-onboarding/SKILL.md`
- `skills/slot-delivery/SKILL.md` and `skills/slot-delivery/scripts/deliver.py`

## Layer A and Layer B Guard

- **Layer A (always active):** Protects secrets, `~/.gemini/config/**`, `$DELIVERY_GATE_HOME/**` writes (exempting `state/worktrees/**`), trust-mutating `delivery-gate` CLI commands (`force_ask`), tracked `.devcontainer/agent-devcontainer/` host files, direct `ssh`/`docker exec` to `devcontainer-orchestrator`, MCP session binding, and `swarm` `workspace: "inherit"`.
- **Layer B and `Stop`:** Delegates to `<delivery_gate_bin> guard check|stop --stdin-json --json` when `.delivery-gate/config.json` exists.

## Run Locally

1. Start the stdio harness loop from the repository root.

```sh
python3 apps/antigravity/antigravity_app.py --stdio
```

2. Send `initialize`, `harness.install`, `harness.check`, `harness.uninstall`, or `guard.eval` NDJSON frames on `stdin`.
