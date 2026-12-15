# delivery-gate-apps

Official app catalog and preset store for `hanzhad/delivery-gate` v2.

## Store Architecture

`delivery-gate` runs external integrations as isolated subprocesses over UTF-8 NDJSON (`api_version: 1`) on `stdin` and `stdout`.
The root catalog file `index.json` (`schema: 1`) indexes official apps, aliases, `sha256` manifest digests, release artifact metadata, and presets.

## Three-Tier Trust Model

1. **Tier 1 (Official Trust Anchor):** `delivery-gate` compiles in the URL of this catalog's `index.json` and verifies every download against `sha256`.
2. **Tier 2 (Owner Sources):** Owners register additional indexes in `$DELIVERY_GATE_HOME/sources.json` via `delivery-gate app source add`.
3. **Tier 3 (Untrusted Project Config):** `.delivery-gate/config.json` cannot declare URLs, local absolute paths, script commands, or unknown apps.

## Option B App Metadata (`app.json`)

Every app ships both a structured `README.md` and declarative `app.json` metadata (`schema: 1`, `api_version: 1`).
The `agent` block provides `when_to_use`, `prerequisites`, `options_schema`, and a portable `config_example` with zero URLs or home paths.

## Official Apps

| App | Aliases | Provides | Summary |
| :--- | :--- | :--- | :--- |
| `github` | `github-issues` | `forge`, `tracker`, `guard` | Integrate GitHub pull requests, GitHub Issues tracking, workflow path protection, and `gh` CLI guard rules. |
| `linear` | — | `tracker` | Validate Linear issue references and synchronize staging plan tickets via Linear GraphQL. |
| `local-worktree` | — | `workspace`, `guard` | Manage isolated git worktrees, session leases, filesystem tools, and checkout write guards. |
| `self-review` | — | `hooks` | Scan diff hunks for debug leftovers, empty assertions, and changed-file count limits. |
| `starter` | — | `hooks` | Provide a neutral hook template that echoes event metadata and checks diff lines for forbidden substrings. |

## Official Presets

| Preset | Requires Apps | Summary |
| :--- | :--- | :--- |
| `local-worktree-github` | `local-worktree`, `github` | Configure `local-worktree` workspaces with GitHub forge and docs-only path relaxation. |
| `dev-slots-github` | `dev-slots`, `github` | Configure `dev-slots` workspaces with GitHub forge and docs-only path relaxation. |
| `agent-devcontainers-github` | `agent-devcontainers`, `github` | Configure `agent-devcontainers` workspaces with GitHub forge, `gh_guard` rules, and docs-only path relaxation. |
| `github-autoreview` | `auto-review` | Require `auto-review` and `human-approval` while excluding automated review body markers. |
| `strict-code-gates` | — | Require CI checks, linter checks, open task references, and test-writer validation. |

## Verification

1. Run the test suite from the repository root.

```sh
python3 -m unittest discover -s tests -v
```

2. Run the publication scanner and syntax compilation check.

```sh
python3 scripts/scan.py --tree .
python3 -m compileall -q apps shared scripts tests
```
