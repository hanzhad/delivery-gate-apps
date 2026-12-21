# coordinator-barrier Rules

`coordinator-barrier` is a declarative guard that blocks mutating tool calls in coordinator sessions.

## Rules

- Delegate file edits, mutating tests, commits, and pushes from coordinator sessions to worker sessions.
- Keep coordinator sessions limited to orchestration, read-only inspection, and merge gate evaluation.
- Do not invoke mutating tools directly from a coordinator session while `coordinator-barrier` is active.
