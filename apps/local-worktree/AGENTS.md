# local-worktree

Treat the host checkout as read-only and isolate all edits, builds, tests, and commits in a leased git worktree.

## Canonical `delivery-gate workspace` Workflow

1. Run `delivery-gate workspace acquire --holder <session_id>` (or `resume`) before editing or testing.
2. Inspect `@main` read-only via `workspace.fs_read`, `workspace.fs_glob`, or `workspace.fs_grep`.
3. Confine writes and commands to the leased worktree under `writable_roots` (`worktrees_dir` or `$PR_GATE_STATE_DIR/worktrees`).
4. Never edit the host checkout, `.delivery-gate/**`, or `$PR_GATE_STATE_DIR/local-leases/**` directly.
5. Keep coordinator sessions read-only when `pr_gate_required` is true.
6. Commit and push on the feature branch, then run `delivery-gate workspace park` or `release` before stopping.
