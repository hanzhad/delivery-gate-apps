# executors Rules

`executors` requires a non-empty `EXECUTORS` block in pull request descriptions.

## Rules

- Include `<!-- EXECUTORS:START -->` and `<!-- EXECUTORS:END -->` markers with at least one entry in the pull request body.
- List the executor roles or agents used for the change inside that block.
- Use `path_rules` to disable `executors` on documentation-only pull requests.
