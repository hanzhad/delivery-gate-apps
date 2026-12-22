# coordinator-barrier

Blocks direct file-editing and mutating tool calls inside coordinator sessions.

## Why It Helps

Keeps high-level coordinators focused on planning and delegation while dedicated worker sessions make code changes.

## How It Works

- Declarative barrier with zero background processes or executable binaries.
- Activates the coordinator-mutation boundary globally or per repository.

## Configuration

Enable `coordinator-barrier` in `$DELIVERY_GATE_HOME/config.json` or `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "apps": {
    "coordinator-barrier": {}
  }
}
```
