# self-review Rules

`self-review` scans unified diffs for debug leftovers, empty assertions, and changed-file limits.

## Rules

- Remove `breakpoint()`, `pdb.set_trace`, `console.log`, `console.debug`, and `debugger;` statements before opening a pull request.
- Replace placeholder assertions such as `assert True`, `assert 1 == 1`, or `self.assertTrue(True)` with real checks.
- Keep changed file counts within `max_files` when configured.
