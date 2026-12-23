---
name: test-writer
description: >-
  Runs a separate test-writer agent before implementation to lock failing
  executable tests against task Acceptance Criteria in a `[test-writer] `
  commit. Use before production code edits when `test-writer` is active.
---

# test-writer Skill

Run a separate `test-writer` agent before implementation to lock failing executable tests against the task `Acceptance Criteria`.

## When to Use

- Run this skill before any production code edits when `test-writer` is active.
- Run the `implementer` role only after the `[test-writer] ` commit is pushed.

## Procedure

1. Read the task problem, boundaries, and `Acceptance Criteria`.
2. Reject the task and return it to the orchestrator if the specification is incomplete or lacks testable `Acceptance Criteria`.
3. Do not write speculative tests when requirements are missing or ambiguous.
4. Write failing executable tests grounded directly in each item of the `Acceptance Criteria`.
5. Include real assertions with zero skip markers or placeholder checks.
6. Touch only test, fixture, or documentation files in the `[test-writer] ` commit.
7. Commit with a `[test-writer] ` subject prefix and push the commit.
8. Hand off the branch to the separate `implementer` agent.

## Implementer Rules

- Do not delete, move to production paths, skip, or weaken `[test-writer] ` tests.
- Do not fit `[test-writer] ` tests to match an incomplete or buggy implementation.
- Fix production code until all `[test-writer] ` tests pass.
