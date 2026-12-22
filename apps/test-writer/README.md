# test-writer

Enforces test-first `[test-writer] ` commits and protects those tests from being weakened later.

## Why It Helps

Makes sure executable tests exist before production code changes and prevents deleting, skipping, or weakening assertions.

## Common Options

- `skip_test_writer`: skip test-first checks when enabled (default `false`).
- `require_commit`: fail when no `[test-writer] ` commit exists on the branch (default `false`).
- `test_globs`: extra file patterns counted as tests.
- `generated_globs` / `fixture_globs`: extra file patterns treated as generated or fixture files.

Use `path_rules` to skip `test-writer` on documentation-only pull requests.

## Install

```sh
delivery-gate app install test-writer
```
