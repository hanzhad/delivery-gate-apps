# host-barrier

Declarative global and project guard that blocks mutating agent actions on the host checkout.

## Behavior

- Activates the declarative `host_checkout_write` barrier with zero executable code.
- Restricts file edits and mutating shell commands to active leased workspace slots or writable roots.
- Ships zero binaries and runs with zero subprocess overhead.

## Configuration

Enable `host-barrier` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "apps": {
    "host-barrier": {}
  }
}
```
