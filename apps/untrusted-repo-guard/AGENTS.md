# untrusted-repo-guard Rules

- Never run raw `git clone`, `gh repo clone`, or `project_clone` for untrusted owners.
- Use `delivery-gate app run untrusted-repo-guard clone <url> <dest>` to clone and scan untrusted repositories.
- Never execute commands or scripts inside a quarantined directory.
- Inspect findings with read-only tools and request owner confirmation before unquarantining or deleting a suspicious repository.
