# engine-self-protection Rules

`engine-self-protection` is a required global declarative guard that protects the delivery-gate perimeter.

## Rules

- Do not edit files in `$DELIVERY_GATE_HOME`, `$PR_GATE_STATE_DIR`, `.delivery-gate/`, or protected harness paths directly.
- Request explicit owner confirmation before running administrative `delivery-gate` CLI mutations or `gate_config_set` and `gate_override_set` calls.
- Keep `engine-self-protection` enabled globally unless the owner disables it explicitly.
