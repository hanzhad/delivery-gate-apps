# pr-slicing

Guidance skill for splitting multi-domain work into small, single-domain vertical pull requests.

## Why It Helps

Keeps pull requests focused, orders foundation changes first, and avoids merge conflicts during parallel work.

## What It Includes

- `SKILL.md`: slicing decision table, foundation-first ordering, and slice plan template.
- `AGENTS.md`: rules for single-domain pull requests and disjoint parallel execution.

## Install

```sh
delivery-gate app install -g pr-slicing
delivery-gate rules sync
```
