# test-writer Rules

`test-writer` enforces test-first commits and post-test-writer assertion integrity.

## Rules

- Create a commit whose subject starts with `[test-writer] ` before changing production code.
- Touch only test, fixture, or doc files inside the `[test-writer] ` commit.
- Include at least one executable test file and one non-commented assertion without skip markers.
- Do not delete, move to production paths, add skip markers to, or weaken assertions in `[test-writer] ` test files.
- Use `path_rules` to disable `test-writer` on documentation-only pull requests.
