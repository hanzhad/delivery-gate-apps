# engine-self-protection

Required global declarative guard that enforces the delivery-gate perimeter.

## Behavior

- Activates the declarative `engine_perimeter` barrier with zero executable code.
- Protects `$DELIVERY_GATE_HOME`, `$PR_GATE_STATE_DIR`, `.delivery-gate/`, and configured harness protected paths.
- Requires owner confirmation on administrative `delivery-gate` CLI mutations and configuration MCP tools.

## Configuration

Enable `engine-self-protection` globally in `$DELIVERY_GATE_HOME/config.json`:

```json
{
  "version": 3,
  "apps": {
    "engine-self-protection": {
      "enabled": true
    }
  }
}
```
