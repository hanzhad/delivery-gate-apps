# shell-harness

Global harness app that installs opt-in `PATH` shims, shell profile entries, and interactive global guard prompts for CLI tools.

## Scope

- `kind`: `harness`
- `provides`: `["harness"]`
- `scopes`: `["global"]`
- `min_engine_version`: `6.1.0`

## Status

This slice registers the app manifest and a minimal `sdk.RunCLI` stub. Shim installation, dispatch, and interactive prompt handlers land in subsequent slices.
