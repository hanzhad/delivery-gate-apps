# secrets-guard

Blocks tool access to local secret files, private keys, and certificates while allowing safe template files.

## Why It Helps

Reduces the risk of accidentally reading, leaking, or modifying sensitive credentials during automated work.

## How It Works

- Blocks references to environment secret files, certificate files, and private key files.
- Allows example, sample, and template files.
- Runs as a declarative rule set with zero background processes or executable binaries.

## Configuration

Enable `secrets-guard` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "apps": {
    "secrets-guard": {}
  }
}
```
