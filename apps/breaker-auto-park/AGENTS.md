# breaker-auto-park Rules

`breaker-auto-park` parks the active workspace when gate evaluation trips `CIRCUIT_BREAKER`.

## Rules

- Run `breaker-auto-park` on the `after` `gate_evaluate` lifecycle stage.
- Stop and request owner triage when `CIRCUIT_BREAKER` parks the active workspace.
