# host-tools-guard

Asks for confirmation before running `sudo`, `winget`, or `choco` commands on the host.

## Why It Helps

Prevents unexpected system-level package installs or privilege escalations without interrupting normal file reads or editing.

## How It Works

- Declarative rule set with zero background processes or executable binaries.
- Checks only shell execution commands.

## Configuration

Enable `host-tools-guard` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "apps": {
    "host-tools-guard": {}
  }
}
```
