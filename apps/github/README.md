# github

Connects `delivery-gate` to GitHub pull requests and enforces safety rules for the `gh` CLI.

## Why It Helps

Handles pull request inspection, creation, comments, commit-graph queries, and controlled merges while blocking unsafe `gh` commands.

## Prerequisites

- Authenticated GitHub CLI (`gh auth status`).

## Common Options

- `approve_on_merge`: approve pull requests automatically before merge when required (default `false`).
- `cli_guard`: configure `allow`, `ask`, or `deny` decisions for `gh pr` subcommands, `blocked_pr_labels`, and `blocked_review_comment_patterns`.

## Install

```sh
delivery-gate app install github
```
