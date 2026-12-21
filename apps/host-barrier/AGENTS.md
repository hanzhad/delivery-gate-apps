# host-barrier Rules

`host-barrier` is a declarative guard that prevents mutating actions on the host checkout.

## Rules

- Acquire an isolated workspace slot or worktree before editing tracked files or running mutating commands.
- Do not modify repository files directly in the host checkout while `host-barrier` is active.
- Use read-only inspection tools on the host checkout only when no file mutation occurs.
