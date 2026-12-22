# ui-architecture

Guidance skill for organizing UI component primitives into three strict zones with `DESIGN.md` token locks.

## Why It Helps

Prevents tangled component dependencies and visual drift across TypeScript, PHP, Go, and Rust projects.

## What It Includes

- `SKILL.md`: three-zone component rules and token, surface, font, and icon locks.
- `references/stack-zone-linters.md`: linter and compiler configurations for four stacks.

## Install

```sh
delivery-gate app install -g ui-architecture
delivery-gate rules sync
```
