# pr-slicing

Pairs single-domain pull request slicing guidance with automated diff-size limits.

## Why It Helps

Helps teams split large features into smaller, easier-to-review pull requests and enforces size limits automatically.

## What It Installs

- `pr-slicing`: guidance for single-domain, foundation-first pull requests.
- `diff-budget`: line and byte limits for production, test, and generated files.

## Configuration

Add this preset to `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "kind": "repo",
  "repo": "acme/demo",
  "default_branch": "main",
  "presets": [
    { "app": "official", "name": "pr-slicing" }
  ]
}
```
