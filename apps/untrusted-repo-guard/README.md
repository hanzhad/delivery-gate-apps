# untrusted-repo-guard

Guard app and hardened clone wrapper for untrusted repositories.

## Capabilities

- `guard`: `guard.eval` intercepts untrusted `git clone`, `gh repo clone`, and `project_clone` calls, blocks execution inside quarantined directories, and requires owner confirmation (`ask`) on `unquarantine`.
- `actions`: `clone`, `scan`, `quarantine-list`, and `unquarantine`.

## Usage

```bash
delivery-gate app run untrusted-repo-guard clone <url> <dest>
delivery-gate app run untrusted-repo-guard scan <dir> --quarantine
delivery-gate app run untrusted-repo-guard quarantine-list
delivery-gate app run untrusted-repo-guard unquarantine <dir> --confirm-owner
```

Quarantine state updates synchronize through an OS-kernel exclusive file lock (`flock` on Unix, `LockFileEx` on Windows).
