# task-spec

Checks that tickets, task briefs, and pull requests include problem, boundaries, and acceptance criteria sections.

## Why It Helps

Ensures every change starts with clear scope and measurable completion criteria before work begins or merges.

## Common Options

- `required_sections`: section names to require (default `["problem", "boundaries", "acceptance_criteria"]`).
- `inherit_from_epic`: inherit missing `problem` and `boundaries` from a parent epic (default `true`).
- `enforce_boardless_subagents`: validate task briefs when no issue tracker is configured (default `true`).
- `require_pr_spec_when_boardless`: validate pull request descriptions when no issue tracker is configured (default `true`).

## Install

```sh
delivery-gate app install task-spec
```
