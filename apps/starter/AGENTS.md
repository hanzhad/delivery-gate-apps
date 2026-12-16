# starter Rules

`starter` serves as the reference `AGENTS.md` template and a lightweight diff-substring hook app.

## Authoring Rules

- Keep each `AGENTS.md` concise, IDE-agnostic, and written in ASD-STE100 English.
- State one idea per sentence and use active voice.
- Document only this app's behavior, options, and agent obligations.
- Never duplicate `delivery-gate` core rules or rules from other apps.

## Hook Rules

- Run `starter` action `check` before `gate_evaluate` to flag `forbidden_substrings` in added diff lines.
- Remove any matched `forbidden_substrings` before requesting a merge gate evaluation when `require_clean` is `true`.
