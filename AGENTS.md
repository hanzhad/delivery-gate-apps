# hanzhad/delivery-gate-apps

Official catalog of isolated apps and public base presets for `hanzhad/delivery-gate` v2.

## Governance Rules

### App Isolation

- Each app owns only its own domain.
- Never reference other apps, foreign `workspace` or `forge` or `tracker` kinds, or external domains inside an app.
- Keep all app code independent of `delivery-gate` `core/` and `adapters/` modules.

### Preset-Only Composition

- Combine workspace, forge, tracker, reviewer, and hook apps exclusively through `presets[]` and `.delivery-gate/config.json`.
- Keep every preset declarative without executable commands, URLs, or local paths.

### Preset Inheritance

- Presets may inherit other presets through `presets[]` up to depth `3`.
- Keep reusable public base blocks in `delivery-gate-apps`.
- Keep personal preset compositions in `delivery-gate-personal-presets`.

### App-Inheritance Ban

- App-to-app inheritance (`extends`, `dependencies`, and `requires_apps` in `app.json`) is forbidden.
- Each app must install and run standalone under `$DELIVERY_GATE_HOME/apps/<name>/` and `apps.lock.json`.
- `scripts/build_index.py` rejects any `app.json` containing `extends`, `dependencies`, or `requires_apps`.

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
