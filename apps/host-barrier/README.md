# host-barrier

Blocks direct file edits and mutating shell commands on your host repository checkout.

## Why It Helps

Ensures changes happen only inside isolated workspace slots or approved writable directories.

## How It Works

- Declarative barrier with zero background processes or executable binaries.
- Enforces the host checkout boundary globally or per repository.

## Configuration

Enable `host-barrier` in `$DELIVERY_GATE_HOME/config.json` or `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "apps": {
    "host-barrier": {}
  }
}
```
