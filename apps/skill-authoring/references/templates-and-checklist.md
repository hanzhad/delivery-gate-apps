# Skill Authoring Templates and Pre-Merge Audit Checklist

Use these copy-paste skeletons and compliance checks when creating or refactoring an Antigravity skill bundle.

## 1. Universal Multi-Stack `SKILL.md` Template (`3–9 KB`)

```markdown
---
name: <verb-noun-slug>
description: >-
  <Action verb + concrete scope and target latency/outcome across stacks>.
  Use when <user verbs, artifacts, and trigger phrases>. Don't use for
  <adjacent job A> (use <sibling-skill-a>) or <adjacent job B> (use
  <sibling-skill-b>).
---

# <Concise Imperative Skill Title>

<1–2 sentences stating the core invariant and verification budget.>

## 1. Core Invariants and Decision Table

Warning: <Critical trap to avoid before executing any command or edit.>

| Condition or Intent | Required Action | Key Guardrail |
| :--- | :--- | :--- |
| <Case A> | <Exact tool or procedure> | <Hard boundary or budget> |
| <Case B> | <Exact tool or procedure> | <Hard boundary or budget> |

## 2. Four-Stack Adapter Summary

Read [references/<stack-details>.md](references/<stack-details>.md) for copy-paste harnesses and configurations.

| Stack | Primary Tooling | Fast Verification Command (`< budget`) | Hard Lock |
| :--- | :--- | :--- | :--- |
| **TypeScript** | <AST / runner> | `<command>` | <What fails the check> |
| **PHP** | <AST / runner> | `<command>` | <What fails the check> |
| **Go** | <AST / runner> | `<command>` | <What fails the check> |
| **Rust** | <AST / runner> | `<command>` | <What fails the check> |

## 3. Execution and Verification Steps

Warning: <Pre-step safety or ordering constraint.>

1. <Imperative action <= 20 words.>
2. <Imperative action <= 20 words.>
3. <Verify positive and negative fixtures exit as expected.>

## 4. Subagent Boundary Contract (When Delegating)

Pass only these three fields when delegating slices to subagents or workflows:

- **Problem:** <Single defect, slice, or deliverable to resolve.>
- **Boundaries:** <Allowed paths, forbidden dependencies, and latency/byte caps.>
- **Acceptance Criteria:** <Deterministic command and observable pass condition.>

## Failure Prevention

| Symptom | Check |
| :--- | :--- |
| <Concrete failure symptom 1> | <Exact command, config key, or invariant to inspect> |
| <Concrete failure symptom 2> | <Exact command, config key, or invariant to inspect> |
```

## 2. Role-Locked and Tool-Wrapper Frontmatter Variants

### 2.1 Internal Multi-Agent Worker or Monitor Skill

```yaml
---
name: <worker-role-skill>
description: >-
  ONLY for the <role> worker whose brief assigns <specific job>. <1-sentence
  job summary>. Coordinators and other workers: do not load this.
disable-slash-command: true
---
```

### 2.2 Explicit `/slash`-Only Heavy Orchestration Skill

```yaml
---
name: <slash-mode-skill>
description: >-
  <Action summary when invoked explicitly by the user via /slash-mode-skill>.
  Use only on explicit user invocation.
disable-model-invocation: true
metadata:
  icon: network
---
```

### 2.3 CLI or MCP Tool Wrapper Skill (Zero Flag Duplication)

```yaml
---
name: <tool-slug>
description: >-
  <Action summary for the external product or local CLI>. Use when <user intent
  or resource URL/artifact>. Don't use for <adjacent product or raw host bypass>.
---
```

Inside a tool-wrapper `SKILL.md`:

1. Verify binary readiness (`command -v <tool>` or `--version`) and obtain user consent before installing anything.
2. Read live CLI flags via `<tool> --help` or `<tool> --cli-skill-path` instead of hardcoding volatile flag tables.
3. Keep credential unlock flows in an owner interactive TTY (`stdin` pipe or manual terminal); never expose secret values over MCP or chat logs.

## 3. Deferred `references/<topic>.md` Template (`< 24,000 B`, `< 800` Lines)

Structure each file under `references/` so an agent can jump directly to one stack or schema and copy a complete, runnable block:

````markdown
# <Reference Title>

<1-sentence scope note linking back to SKILL.md invariants.>

## 1. TypeScript

```ts
// Minimal, complete, zero-placeholder configuration or harness (< 35 lines)
```

- **Positive fixture:** <Valid input that must exit 0.>
- **Negative fixture:** <Forbidden construct that must exit non-zero.>

## 2. PHP
...

## 3. Go
...

## 4. Rust
...
````

## 4. Mechanical Bundle Compliance Test Template (`Python unittest`)

Add a deterministic `< 10 ms` compliance test for every declarative skill bundle:

```python
def test_<skill_slug>_bundle_contract(self) -> None:
    text = self._assert_declarative_skill_bundle(
        "<skill-name>",
        [
            "SKILL.md",
            "references/<reference-file>.md",
        ],
        forbid_project_lore=True,
    )
    for required in (
        "Use when",
        "Don't use for",
        "Failure Prevention",
        "references/<reference-file>.md",
    ):
        self.assertIn(required, text, f"<skill-name>/SKILL.md must mention {required!r}")
```

Ensure `_assert_declarative_skill_bundle` checks all seven invariants:

1. **Exact file inventory:** Only `SKILL.md` and declared `references/*.md` files exist (no stray scratch files or untracked binaries).
2. **UTF-8 without BOM + `LF`:** Raw bytes contain zero `\r\n` sequences and do not start with `\xef\xbb\xbf`.
3. **Byte ceilings:** `SKILL.md < 12,000` bytes (`3,000–9,000` B target) and every `references/*.md < 24,000` bytes (`< 800` lines).
4. **Valid frontmatter:** File starts with `---\nname: <skill-name>\n` and passes `check-skill-frontmatter.sh`.
5. **Bidirectional routing:** `SKILL.md` declares both `Use when` and `Don't use for`.
6. **Zero lore or infra leakage:** Files contain zero hardcoded product names, private repository paths, or host-only wrapper terms.
7. **Documentation parity:** Plugin `README.md` and repository `AGENTS.md` list `skills/<skill-name>`.

## 5. Pre-Merge Audit Checklist

| Gate | Mechanical Check | Pass Criterion |
| :--- | :--- | :--- |
| **Frontmatter keys** | `bash scripts/check-skill-frontmatter.sh` | `0` unknown top-level YAML keys; `< 24,000 B` ceiling. |
| **Routing boundaries** | Inspect `description` in `SKILL.md` | Contains action summary, `Use when`, and `Don't use for` sibling redirects. |
| **Progressive disclosure** | `wc -c` and `wc -l` across bundle files | `SKILL.md` `3–9 KB` (`< 12 KB`); each `references/*.md < 24 KB` and `< 800` lines. |
| **`ASD-STE100` prose** | Sentence-by-sentence review | Steps `<= 20` words (imperative), descriptions `<= 25` words, `Warning:` before actions. |
| **Boundary contracts** | Inspect subagent/workflow sections | Prompts pass only `Problem`, `Boundaries`, and `Acceptance Criteria`. |
| **Secret & lore scan** | `bash scripts/check-skills-secrets.sh` + unit tests | `0` secret patterns, `0` project-lore strings, `0` CRLF or BOM bytes. |
| **Installer parity** | `python3 scripts/install-antigravity.py --check` | Installed `~/.gemini/config/plugins/<plugin>` matches source byte-for-byte. |
