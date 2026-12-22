# pr-auto-assign

Assigns configured usernames to each pull request automatically after it opens.

## Why It Helps

Routes new pull requests to the right owners immediately with no manual triage step.

## Common Options

- `assignees`: list of usernames to assign on new pull requests.

## Behavior

- Skips assignment in read-only mode or when required fields are empty.
- Reports an infrastructure error if the forge assignment call fails.

## Install

```sh
delivery-gate app install pr-auto-assign
```
