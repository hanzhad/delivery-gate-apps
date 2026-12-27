# git-push-guard

Blocks direct `git push` commands targeting the default branch, configured protected branches, bulk pushes, and wildcard refspecs.

## What It Blocks

- Direct pushes to the repository default branch (when `protect_default_branch` is `true`).
- Direct pushes matching enabled `protected_branches` glob rules.
- Bulk pushes using `--all`, `--branches`, `--mirror`, or matching `:` refspecs (when `block_all_mirror` is `true`).
- Wildcard refspecs containing `*`, `?`, or `[` (when `block_wildcard_refspecs` is `true`).
- Implicit or symbolic pushes (`git push`, `git push origin HEAD`) when the current branch is unknown, according to `unknown_branch_action` (`deny`, `ask`, or `allow`).

## Install

```sh
delivery-gate app install git-push-guard
```
