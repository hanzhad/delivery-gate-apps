# shell-harness Rules

`shell-harness` is a global harness app for opt-in `PATH` shims, shell profile entries, and interactive global guard prompts.

## Rules

- Run `shell-harness` only in global scope (`$DELIVERY_GATE_HOME/config.json`).
- Keep `env_allowlist` limited to `DELIVERY_GATE_GUARDED`, `DELIVERY_GATE_BYPASS`, and `DELIVERY_GATE_NON_INTERACTIVE`.
- Never bypass global guard prompts without explicit owner confirmation.
