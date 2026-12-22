# local-worktree

Manages isolated local `git worktree` directories and protects your main checkout from direct edits.

## Why It Helps

Gives you isolated working directories on your own machine with no container runtime required.

## Prerequisites

- `git` 2.25 or newer on `PATH`.

## Common Options

- `worktrees_dir`: directory used to store isolated worktrees (default `$PR_GATE_STATE_DIR/worktrees`).

## Install

```sh
delivery-gate app install local-worktree
```
