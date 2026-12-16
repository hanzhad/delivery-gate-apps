# pr-auto-assign Rules

`pr-auto-assign` assigns configured pull request assignees after pull request creation.

## Rules

- Configure valid assignee usernames in `options.assignees` under `apps.pr-auto-assign.hooks`.
- Verify `gh auth status` succeeds when `pr-auto-assign` fails with `BLOCKED_INFRA`.
