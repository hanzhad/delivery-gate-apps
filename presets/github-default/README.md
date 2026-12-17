# github-default

Configure minimal GitHub forge, check-run, and merge policy gates.

## When to Use

Use this preset as a minimal default for repositories on GitHub that require CI checks, lint checks, and merge policy enforcement.

## Required Apps

- `github`
- `check-run`
- `pr-policy`

## What It Configures

- Enables `apps.github` (`forge` and `guard`).
- Enables `apps.ci` (`check-run` with `require_ci: true`) and `apps.lint` (`check-run` with `require_lint: true`).
- Enables `apps.pr-policy` with `merge_policy: "auto"`.

## Example Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 3,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "github-default" }
  ]
}
```
