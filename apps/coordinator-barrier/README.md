# coordinator-barrier

Declarative global and project guard that blocks mutating tool calls from coordinator sessions.

## Behavior

- Activates the declarative `coordinator_mutating_tools` barrier with zero executable code.
- Prevents coordinator sessions from executing mutating tools directly and enforces worker delegation.
- Ships zero binaries and runs with zero subprocess overhead.

## Configuration

Enable `coordinator-barrier` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "apps": {
    "coordinator-barrier": {}
  }
}
```
