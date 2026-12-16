# GitHub Issues Tracker Rules

- **Issue references:** Reference an open GitHub issue (`owner/repo#N` or `#N`) in the pull request description when `github-issues` is active.
- **Staging plan markers:** Never remove or alter `<!-- plan:... -->` or `<!-- task:... -->` markers in plan issues.
- **Configuration:** Configure `github-issues` under `apps.github-issues` in `.delivery-gate/config.json` (`version: 3`) with `repos`.
- **Authentication:** Verify `gh auth status` before validating issue references or creating plan tickets.
