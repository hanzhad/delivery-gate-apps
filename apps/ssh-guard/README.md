# ssh-guard

Declarative global and project guard that blocks tool access to `~/.ssh` and `.ssh` credential paths.

## Behavior

- Denies tool arguments that reference `~/.ssh`, `.ssh`, `~/.ssh/...`, or `.ssh/...` paths.
- Ignores plain `ssh user@host` CLI commands that do not reference `.ssh` paths.
- Ships zero binaries and evaluates purely through `guard.ask_rules`.

## Configuration

Enable `ssh-guard` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "apps": {
    "ssh-guard": {}
  }
}
```
