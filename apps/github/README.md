# github

Connects `delivery-gate` to GitHub pull requests and enforces safety rules for the `gh` CLI.

## Why It Helps

Handles pull request inspection, creation, comments, and controlled merges while protecting workflow files and blocking unsafe `gh` commands.

## Prerequisites

- Authenticated GitHub CLI (`gh auth status`).

## Common Options

- `approve_on_merge`: approve pull requests automatically before merge when required (default `false`).
- `protect_workflows`: require owner confirmation for changes under `.github/workflows/**` (default `false`).
- `gh_guard`: override `allow`, `ask`, or `deny` decisions for specific `gh` subcommands.

## Install

```sh
delivery-gate app install github
```
