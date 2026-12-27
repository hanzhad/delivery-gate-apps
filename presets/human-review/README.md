# human-review

Requires at least one human pull request approval on the latest commit without coupling to a specific forge preset.

## Why It Helps

Ensures a person reviews the latest commit before changes merge into your default branch.

## What It Installs

- `human-approval`: counts approving reviews from non-bot users on the current commit.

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
    { "app": "official", "name": "human-review" }
  ]
}
```
