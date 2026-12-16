# Linear Tracker Rules

`linear` validates Linear issue references and synchronizes staging plan tickets via Linear GraphQL.

## Rules

- Reference an open Linear issue key (for example `ENG-42`) in the pull request body.
- Use issue keys whose team prefix matches the configured `teams` allowlist.
- Never remove or alter `<!-- plan:... -->` or `<!-- task:... -->` markers in Linear plan issues.
- Verify `LINEAR_API_KEY` is configured before running tracker checks or staging plan sync.
