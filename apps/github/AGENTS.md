# GitHub Forge Rules

- **Merge gate:** Never run `gh pr merge` (with or without `--admin`). Merge pull requests only through `gate_merge` or `delivery-gate <PR> --merge`.
- **Blocked commands:** Never run `gh repo delete` or mutate pull requests, reviews, statuses, or check runs through `gh api`.
- **CLI guard:** Configure `cli_guard` (`pr_create_slot`, `pr_create`, `pr_close`, `pr_reopen`, `pr_review`, `blocked_pr_labels`, `blocked_review_comment_patterns`) under `apps.github` in `.delivery-gate/config.json` (`version: 4`).
- **Authentication:** Verify `gh auth status` before running forge checks or pull request commands.
