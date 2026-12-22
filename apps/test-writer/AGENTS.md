# test-writer Rules

`test-writer` enforces test-first commits and post-test-writer assertion integrity.

## Rules

- Run a separate `test-writer` agent before starting the `implementer` phase.
- Ground every test directly in the task `Acceptance Criteria`.
- Reject the task and return it to the orchestrator when the specification is incomplete or lacks testable `Acceptance Criteria`.
- Create a commit whose subject starts with `[test-writer] ` before changing production code.
- Touch only test, fixture, or doc files inside the `[test-writer] ` commit.
- Include at least one executable test file and one non-commented assertion without skip markers.
- In the `implementer` phase, never delete, move to production paths, add skip markers to, weaken, or fit `[test-writer] ` test files to the implementation.
- Use `path_rules` to disable `test-writer` on documentation-only pull requests.
