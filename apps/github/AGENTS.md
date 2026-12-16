# GitHub Forge Rules

- **Merge gate:** Never run `gh pr merge` (with or without `--admin`). Merge pull requests only through `gate_merge` or `delivery-gate <PR> --merge`.
- **Blocked commands:** Never run `gh repo delete` or pass `--add-label` with `no-review`. Never enable pull request auto-merge through `gh api`.
- **Workflow protection:** Expect `NEEDS_OWNER` when a pull request changes `.github/workflows/**` and `protect_workflows` is `true`.
- **Configuration:** Configure `github` under `apps.github` in `.delivery-gate/config.json` (`version: 3`). Use the `github-issues` app separately for GitHub Issues tracking.
- **Authentication:** Verify `gh auth status` before running forge checks or pull request commands.
