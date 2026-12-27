# git-push-guard Rules

`git-push-guard` blocks direct `git push` commands targeting protected branches, bulk pushes, and wildcard refspecs.

## Rules

- Do not push directly to the default branch or branches matching enabled `protected_branches` rules.
- Do not run `git push --all`, `git push --branches`, `git push --mirror`, or matching `:` refspecs.
- Do not push wildcard refspecs (`*`, `?`, `[`).
- Push to a feature branch and open a pull request instead.
