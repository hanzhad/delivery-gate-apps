# github-issues

Validates GitHub issue references on pull requests and keeps staging plan tickets in sync via the `gh` CLI.

## Why It Helps

Links every pull request to tracked work so reviewers have clear context and plan tickets stay accurate.

## Prerequisites

- Authenticated GitHub CLI (`gh auth status`).

## Common Options

- `repos`: allowed `owner/repo` slugs for issue references.
- `required`: require at least one open GitHub issue reference (default `true`).

## Install

```sh
delivery-gate app install github-issues
```
