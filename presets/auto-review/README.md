# auto-review

Adds forge-agnostic automated pull request review checks to your merge gate.

## Why It Helps

Lets trusted review bots approve pull requests without coupling your review policy to a specific forge preset.

## What It Installs

- `auto-review`: verifies automated review approvals or trusted check runs with `allow_neutral: true`.

## Configuration

Combine this preset with a forge preset in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "github-default" },
    { "app": "official", "name": "auto-review" }
  ]
}
```
