# Delivery Gate

`delivery-gate` enforces pull request merge gates and workspace isolation policies.

- **Project configuration:** A `.delivery-gate/` directory enables project gate enforcement. Update `.delivery-gate/config.json` only with `gate_config_set` or `delivery-gate config set`.
- **On-demand inspection:** Inspect resolved configuration with `gate_config_get` or `delivery-gate config get --resolved` when you need policy details.
- **Canonical merge:** Merge pull requests only through `gate_merge` or `delivery-gate <PR> --merge`. On `NEEDS_OWNER`, ask the owner first, then call `gate_merge` with `confirm_owner: true`. Never bypass the gate with raw forge merge commands.
- **Stop verdicts:** On `NEEDS_OWNER`, `CIRCUIT_BREAKER`, `PR_TOO_LARGE`, and `BLOCKED_INFRA`, explain the concrete reason and required action in plain language instead of dumping a raw error code.
- **Self-discovery:** Run `delivery-gate --help` for commands and `delivery-gate app list` for installed apps.
