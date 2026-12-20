---
name: skill-authoring
description: >-
  Authors, refactors, and audits Google-style Antigravity skills with strict
  verb routing, progressive disclosure, decision tables, and bundle compliance
  tests. Use when creating a new SKILL.md, splitting or shrinking an oversized
  skill, adding multi-stack references, or auditing a skill against Google and
  handbook standards. Don't use for Antigravity discovery precedence or
  hooks/MCP schemas (use agy-customizations), plugin enable/disable lifecycle
  (use plugin), or legacy workflow file migration (use migrate-workflows).
---

# Google-Style Skill Authoring

Design compact, deterministic Antigravity skill bundles (`SKILL.md` plus on-demand `references/*.md`). Load only routing metadata at startup, isolate one lifecycle verb per skill, and enforce mechanical byte, encoding, and boundary checks.

## 1. Placement and Packaging Decision Table

Choose the narrowest customization container before creating files:

| Artifact Need | Target Location | Key Guardrail |
| :--- | :--- | :--- |
| Always-on rule needed on every turn | `rules/AGENTS.md` or repo `AGENTS.md` | Plain Markdown without YAML frontmatter; keep global rules `< 2,500 B`. |
| Universal cross-repo workflow or stack matrix | `antigravity/plugins/handbook/skills/<name>/` | Keep `SKILL.md < 12,000 B` (`3–9 KB` target) and move details to `references/*.md`. |
| Single-repository domain runbook | `<repo>/.agents/skills/<name>/SKILL.md` | Check into repository VCS; avoid installing single-repo lore globally. |
| CLI or stdio MCP tool wrapper | `<tool-repo>/plugin/skills/<name>/SKILL.md` | Delegate flag syntax to `<tool> --help` or `--cli-skill-path`; zero duplicated flags. |
| Active gate app repo-projected hint | `<gate-apps>/apps/<id>/skills/<name>/SKILL.md` | Single flat `SKILL.md` only (projected `dg-*` app skills copy `SKILL.md` without `references/`). |

## 2. Frontmatter Routing and Role Locks

Warning: Antigravity injects only `name` and `description` at startup and ignores Claude-only `when_to_use` keys. Put all trigger conditions inside `description` and declare only supported frontmatter keys (`name`, `description`, `disable-model-invocation`, `user-invocable`, `disable-slash-command`, `metadata`, `license`, `compatibility`, `allowed-tools`).

1. **Write a three-part `description`:** State `<Action summary with scope and metric>. Use when <user verbs and trigger phrases>. Don't use for <adjacent tasks redirected to named sibling skills>.`
2. **Slice one lifecycle verb per skill:** Separate authoring from auditing (`fast-tests` versus `test-audit`) and exploration from editing or implementation (`explore-designs`, `edit-design`, `design-critique`, `design-to-code`).
3. **Apply multi-agent and invocation locks:**

| Execution Role | Required Frontmatter Lock | Operational Effect |
| :--- | :--- | :--- |
| Standard model and `/slash` skill | `name` + `description` | Model activates on matching tasks; user can invoke `/<name>`. |
| Explicit `/slash`-only heavy mode | `disable-model-invocation: true` | Blocks autonomous model activation until the user types `/<name>`. |
| Internal worker or monitor skill | `disable-slash-command: true` + `ONLY for...` prefix | Hides from `/` menu and warns `Coordinators and other workers: do not load this.` |
| Custom UI skill icon | `metadata.icon` (optional `metadata.logo`) | Supplies UI metadata without failing top-level YAML key validators. |

## 3. Progressive Disclosure, Role Layering, and Multi-Stack Design

Warning: Never clone separate skills per programming language (`<skill>-ts`, `<skill>-php`, `<skill>-go`, `<skill>-rust`). Author one universal skill with a stack-adapter summary table in `SKILL.md` and copy-paste harnesses in `references/*.md`.

- **Byte and line budgets:** Keep `SKILL.md` between `3,000` and `9,000` bytes (`< 12,000 B` bundle cap; `< 24,000 B` platform cap). Keep each `references/*.md` file under `24,000` bytes and `800` lines so one `read_file` call loads it without truncation.
- **Encoding and hygiene:** Save every file as UTF-8 without BOM using `LF` line endings. Strip all hardcoded brand names, repository file paths, secret literals, and host-specific infrastructure terms.
- **Four-layer separation of concerns:**
  1. *Specialist engine:* Let dedicated design, compiler, or AST tools own specialist craft instead of inventing prose heuristics.
  2. *CLI syntax:* Query `<tool> --help` or a CLI-bundled skill path at runtime instead of pasting volatile flag lists.
  3. *Host skill (`SKILL.md`):* Own readiness gates, user consent, decision routing, and verification steps.
  4. *Subagent prompts:* Restrict delegated subagent and workflow briefs strictly to `Problem`, `Boundaries`, and `Acceptance Criteria`.

## 4. Mandatory `SKILL.md` Anatomy and `ASD-STE100` Prose

Write all skill prose in `ASD-STE100` controlled technical prose. State one idea or action per sentence. Keep procedural sentences `<= 20` words in imperative mood, descriptive sentences `<= 25` words, and paragraphs `<= 6` sentences. Place `Warning:` lines **before** the action they guard.

Include three Google structural devices in every procedural skill:

1. **Decision and Guardrail Tables:** Map `Intent or Condition | Action | Key Guardrail` so agents select branches without guessing.
2. **Copy-Paste Minimal Templates:** Provide valid configurations, schemas, or contracts in `SKILL.md` or `references/*.md` rather than prose descriptions.
3. **`Failure Prevention` Table:** End `SKILL.md` with a `Symptom | Check` table mapping common runtime traps to deterministic checks.

## 5. Authoring and Verification Workflow

Read [references/templates-and-checklist.md](references/templates-and-checklist.md) for copy-paste `SKILL.md` skeletons, role-locked frontmatter blocks, `references/*.md` layouts, and `unittest` compliance assertions.

Warning: Add or update automated bundle compliance tests before committing new skill files in gated repositories.

1. Confirm no existing sibling skill owns the target lifecycle verb; add mutual `Don't use for` redirects.
2. Draft `SKILL.md` (`3–9 KB`) using `ASD-STE100` prose, pre-action warnings, decision tables, and `Failure Prevention`.
3. Extract language-specific configs, schemas, and code fixtures into `references/*.md` (`< 24,000 B` and `< 800` lines each).
4. Register exact expected file paths and required invariants in the plugin compliance test suite.
5. Run frontmatter, secret, unit-test, and installer drift checks; confirm every check exits `0`.

## Failure Prevention

| Symptom | Check |
| :--- | :--- |
| Agent misses the skill or loads an overlapping sibling | Verify `description` combines action summary, `Use when` verbs, and `Don't use for` redirects (never `when_to_use`). |
| Coordinator loads a worker-only procedure in `/swarm` | Start `description` with `ONLY for...`, end with `do not load this`, and set `disable-slash-command: true`. |
| `check-skill-frontmatter.sh` rejects YAML frontmatter | Remove unknown top-level keys; nest `icon` and `logo` under `metadata`. |
| Base activation bloats context or `read_file` truncates a reference | Trim `SKILL.md` below `9,000 B` and keep each `references/*.md` file below `24,000 B` and `800` lines. |
| Skill breaks across repositories or leaks internal lore | Remove project-specific identifiers, repository paths, and internal infrastructure terms; test positive and negative fixtures. |
| Bundle test fails on line endings or encoding | Save files as UTF-8 without BOM with `LF` (`\n`) line endings only. |
