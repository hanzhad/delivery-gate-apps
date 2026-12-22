# untrusted-repo-guard

Screens clones of untrusted repositories, quarantines suspicious checkouts, and blocks running code inside quarantine.

## Why It Helps

Protects your machine when inspecting unfamiliar third-party repositories.

## CLI Usage

```sh
delivery-gate app run untrusted-repo-guard clone <url> <dest>
delivery-gate app run untrusted-repo-guard scan <dir> --quarantine
delivery-gate app run untrusted-repo-guard quarantine-list
delivery-gate app run untrusted-repo-guard unquarantine <dir> --confirm-owner
```
