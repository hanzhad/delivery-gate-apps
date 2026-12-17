---
name: local-worktree
description: >-
  Acquire, edit, test, commit, and release isolated git worktrees through
  delivery-gate workspace while keeping the host checkout read-only.
---

# Local Git Worktree Delivery Workflow

Isolate all code edits, test runs, commits, and pushes inside a leased git worktree.

1. Run `delivery-gate workspace acquire --holder <session_id>` (or `resume`) from the project root.
2. Edit files, run tests, commit, and push only inside the returned `worktree_path`.
3. Never write to the host checkout, `.delivery-gate/**`, or `$PR_GATE_STATE_DIR/local-leases/**`.
4. Verify a clean worktree, then run `delivery-gate workspace park` or `release` (use `--discard` only with owner approval).
