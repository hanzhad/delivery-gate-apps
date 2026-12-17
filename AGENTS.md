# hanzhad/delivery-gate-apps

Official catalog of isolated apps and public base presets for `hanzhad/delivery-gate` v3.

## Architectural Principles

### Pure Adapters

- Implement each app as a standalone `api_version: 1` JSON-over-stdio adapter independent of `delivery-gate` `core/`, `runtime/`, and `adapters/` modules.
- Separate infrastructure failures (`BLOCKED_INFRA`: missing tools, missing auth, network/5xx errors) from invalid inputs or findings (`INVALID` / `FINDINGS`).
- Read secrets only from host-injected environment variables declared in `app.json` `env_allowlist` and `env_prefixes`; never read `~/.delivery-gate/.env` or `<repo>/.delivery-gate/.env` directly.
- Back every rule in an app `AGENTS.md` with a concrete code barrier (manifest schema, guard rule, reviewer check, hook action, or unit test).

### Segregated Apps

- Each app owns only its own domain.
- Never import, invoke, or reference sibling apps, foreign `workspace` / `forge` / `tracker` kinds, or external domains inside an app (`app.json`, source, docs, or tests).
- Never add `extends`, `dependencies`, or `requires_apps` in `app.json`.
- Ensure every app installs, starts over `--stdio`, and passes its own tests when copied alone without any sibling apps.

### Composition Only via Presets & Config

- Combine `workspace`, `forge`, `tracker`, `reviewer`, `hooks`, and `guard` apps exclusively through `presets[]` (depth `<= 3`) and `.delivery-gate/config.json`.
- Keep every preset declarative without executable commands, URLs, or local paths.
- Keep the public default preset minimal (`github` + `check-run` + `pr-policy`).

## Catalog Maintenance

1. Update `apps/<name>/` or `presets/<name>/`.
2. Rebuild `index.json` with `python3 scripts/build_index.py`.
3. Never edit `index.json` by hand.
4. Keep LF line endings across all manifests, presets, scripts, and `index.json`.

## Verification

Run these commands before opening a pull request:

```bash
python3 scripts/build_index.py --check
python3 -m unittest discover -s tests -v
python3 -m compileall -q apps shared scripts tests
python3 scripts/scan.py --tree . --own-repo hanzhad/delivery-gate-apps
python3 scripts/scan.py --history --own-repo hanzhad/delivery-gate-apps
```

## Commits and Prose

- Use Conventional Commits (`feat(...)`, `fix(...)`, `refactor(...)`, `docs(...)`, `chore(...)`).
- Write all documentation, comments, commit messages, and pull requests in ASD-STE100 English.
- State one idea per sentence, use active voice, and keep procedural steps `<= 20` words.
