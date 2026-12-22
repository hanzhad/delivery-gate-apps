# engine-self-protection

Protects `delivery-gate` binaries, configuration files, lockfiles, and state directories from unauthorized edits.

## Why It Helps

Prevents accidental or unauthorized tampering with the rules and tools that enforce your merge gates.

## What It Protects

- `$DELIVERY_GATE_HOME`, `$PR_GATE_STATE_DIR`, and `.delivery-gate/`.
- Configured IDE plugin paths and administrative `delivery-gate` commands.
- Runs as a declarative barrier with zero executable binaries.

## Configuration

Enable `engine-self-protection` globally in `$DELIVERY_GATE_HOME/config.json`:

```json
{
  "version": 4,
  "apps": {
    "engine-self-protection": {
      "enabled": true
    }
  }
}
```
