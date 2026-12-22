# downstream-remind

Shows an advisory reminder when a pull request changes files matching configured glob patterns.

## Why It Helps

Reminds contributors about follow-up steps (such as updating docs or downstream repos) without blocking the merge.

## Common Options

- `when_any_files_match`: list of file glob patterns that trigger the reminder.
- `message`: reminder text displayed when a pattern matches.

## Install

```sh
delivery-gate app install downstream-remind
```
