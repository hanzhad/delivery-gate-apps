# ssh-guard

Blocks tool access to local SSH credential directories and private keys while allowing normal `ssh` commands.

## Why It Helps

Protects your SSH keys from accidental reads or edits without breaking everyday remote connections.

## How It Works

- Blocks tool arguments targeting user or repository SSH credential folders.
- Allows plain `ssh user@host` commands that do not inspect key files.
- Runs as a declarative rule set with zero background processes or executable binaries.

## Configuration

Enable `ssh-guard` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "apps": {
    "ssh-guard": {}
  }
}
```
