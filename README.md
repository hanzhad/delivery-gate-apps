# delivery-gate-apps

Official app catalog and preset store for `hanzhad/delivery-gate` v2.

## Store Architecture

`delivery-gate` runs external integrations as isolated subprocesses over UTF-8 NDJSON (`api_version: 1`) on `stdin` and `stdout`.
The root catalog file `index.json` (`schema: 1`) is a compiled artifact generated from `apps/*/app.json` and `presets/*/preset.json` via `python3 scripts/build_index.py`.
Do not edit `index.json` manually; regenerate it with `python3 scripts/build_index.py` and verify it with `python3 scripts/build_index.py --check`.

## Three-Tier Trust Model

1. **Tier 1 (Official Trust Anchor):** `delivery-gate` compiles in the URL of this catalog's `index.json` and verifies every download against `sha256`.
2. **Tier 2 (Owner Sources):** Owners register additional indexes in `$DELIVERY_GATE_HOME/sources.json` via `delivery-gate app source add`.
3. **Tier 3 (Untrusted Project Config):** `.delivery-gate/config.json` cannot declare URLs, local absolute paths, script commands, or unknown apps.

## Option B App Metadata (`app.json`)

Every app ships both a structured `README.md` and declarative `app.json` metadata (`schema: 1`, `api_version: 1`).
The `agent` block provides `when_to_use`, `prerequisites`, `options_schema`, and a portable `config_example` with zero URLs or home paths.

## App Isolation and Preset Composition

- **App isolation:** Each app owns only its own domain and contains zero references to other apps or foreign domains.
- **Preset-only composition:** Combine workspace, forge, tracker, reviewer, and hook apps only through `presets[]` and `.delivery-gate/config.json`.
- **Preset inheritance:** Presets can inherit other presets through `presets[]` up to depth `3`.
- **App-inheritance ban:** App-to-app inheritance (`extends`, `dependencies`, and `requires_apps` in `app.json`) is forbidden. Each app installs standalone under `$DELIVERY_GATE_HOME/apps/<name>/` and `apps.lock.json`.

## Official Apps

| App | Aliases | Provides | Summary |
| :--- | :--- | :--- | :--- |
| `antigravity` | — | `harness`, `guard` | Install the Antigravity plugin bundle, MCP server definitions, standalone `guard` binary, and thin `deliver.py` bridge. |
| `auto-review` | — | `reviewer` | Evaluate automated pull request review verdicts and daemon health via the `auto-review` CLI. |
| `agent-devcontainers-orchestrator` | — | `workspace`, `guard` | Manage isolated `devcontainer-orchestrator` slots, lease tokens, filesystem operations, and slot command guards. |
| `github` | `github-issues` | `forge`, `tracker`, `guard` | Integrate GitHub pull requests, GitHub Issues tracking, workflow path protection, and `gh` CLI guard rules. |
| `linear` | — | `tracker` | Validate Linear issue references and synchronize staging plan tickets via Linear GraphQL. |
| `local-worktree` | — | `workspace`, `guard` | Manage isolated git worktrees, session leases, filesystem tools, and checkout write guards. |
| `pr-auto-assign` | — | `hooks` | Assign configured pull request assignees after pull request creation. |
| `self-review` | — | `hooks` | Scan diff hunks for debug leftovers, empty assertions, and changed-file count limits. |
| `starter` | — | `hooks` | Provide a neutral hook template that echoes event metadata and checks diff lines for forbidden substrings. |

## Official Presets

Each preset lives in its own directory (`presets/<name>/preset.json` and `presets/<name>/README.md`).

| Preset | Requires Apps | Summary |
| :--- | :--- | :--- |
| `local-worktree-github` | `local-worktree`, `github` | Configure `local-worktree` workspaces with GitHub forge and docs-only path relaxation. |
| `agent-devcontainers-github` | `agent-devcontainers-orchestrator`, `github` | Configure `agent-devcontainers-orchestrator` workspaces with GitHub forge and docs-only path relaxation. |
| `github-autoreview` | `auto-review`, `human-approval` | Require `auto-review` and `human-approval` while excluding automated review body markers. |
| `github-reviewers` | `check-run`, `human-approval` | Require passing check runs and human approval on GitHub pull requests. |
| `strict-code-gates` | `test-writer` | Require CI checks, linter checks, open task references, test-writer validation, and automatic merge policy. |

## Cross-Platform Nuitka Builds

The release workflow builds `--standalone` Nuitka archives for `windows-amd64`, `linux-amd64`, and `darwin-arm64` via `scripts/build_nuitka.py`.
Run `scripts/update_index_release.py` after a release to populate archive `sha256` values and refresh `manifest_sha256` entries in `index.json`.

## Verification

1. Run the test suite from the repository root.

```sh
python3 -m unittest discover -s tests -v
```

2. Run the index check, publication scanner, and syntax compilation check.

```sh
python3 scripts/build_index.py --check
python3 scripts/scan.py --tree .
python3 scripts/scan.py --history
python3 -m compileall -q apps shared scripts tests
```
