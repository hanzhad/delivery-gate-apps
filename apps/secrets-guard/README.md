# secrets-guard

Declarative global and project guard that blocks tool access to `.env`, `*.pem`, and `*.key` secret files.

## Behavior

- Denies tool arguments that reference `.env`, non-template `.env.*`, `*.pem`, or `*.key` files.
- Allows `.env.example`, `.env.sample`, and `.env.template` files.
- Ships zero binaries and evaluates purely through RE2-compatible `guard.ask_rules`.

## Configuration

Enable `secrets-guard` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "apps": {
    "secrets-guard": {}
  }
}
```
