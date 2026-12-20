# host-tools-guard

Declarative global and project guard that requires owner confirmation for `sudo`, `winget`, and `choco` commands.

## Behavior

- Prompts with `action: "ask"` on unwrapped `exec_tools` commands that invoke `sudo`, `winget`, or `choco`.
- Sets `exec_only: true` so non-exec tools and file reads are unaffected.
- Ships zero binaries and evaluates purely through RE2-compatible `guard.ask_rules`.

## Configuration

Enable `host-tools-guard` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "apps": {
    "host-tools-guard": {}
  }
}
```
