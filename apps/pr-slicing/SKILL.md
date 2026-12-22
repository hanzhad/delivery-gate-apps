---
name: pr-slicing
description: >-
  Splits multi-domain changes into single-domain vertical pull request slices
  with ordered foundation landing and parallel disjoint execution. Use when
  planning a multi-file feature, breaking down a cross-domain refactor, or
  decomposing an oversized pull request before writing code. Don't use for
  writing unit tests (use fast-tests), auditing test suites (use test-audit),
  or authoring skills (use skill-authoring).
---

# Pull Request Slicing

Deliver changes as single-domain vertical slices that merge cleanly on the first review cycle. Keep every pull request small, self-contained, and verifiable without coupling unrelated subsystems.

## 1. Slicing Decision Table

Select the slicing strategy before creating branches or editing files:

| Change Shape | Slicing Action | Key Guardrail |
| :--- | :--- | :--- |
| One domain, one behavior, small diff | Deliver as one vertical slice. | Include tests, code, and docs for that domain only. |
| Shared stateful primitive plus callers | Land the shared stateful primitive first; follow with consumer migrations. | Merge the foundation slice before opening dependent consumer PRs. |
| Multiple independent domains | Split into parallel slices with disjoint file ownership. | Zero shared production files across concurrent branches. |
| Mechanical refactor plus behavior change | Land the behavior-preserving refactor in a separate PR first. | Keep the refactor PR free of functional changes. |
| Large single-domain feature | Split into sequential vertical increments behind a safe boundary. | Every merged increment must keep the main branch green and deployable. |

## 2. Vertical Slicing Principles

Warning: Never bundle unrelated domains into one pull request even when the total line count looks small. Reviewers reject multi-domain diffs more often because invariants interact across boundaries.

- **One domain per pull request:** Assign each pull request one clear architectural boundary (for example, storage schema, domain logic, CLI surface, or documentation).
- **Vertical completeness:** Pair production code with its unit tests and contract updates inside the same slice so each PR proves its own behavior.
- **Foundation before consumers:** Introduce shared stateful primitives, interfaces, and migrations in a dedicated slice before starting consumer migrations.
- **Disjoint parallel execution:** Execute multiple slices in parallel only when their file paths, generated indexes, and public contracts are strictly disjoint.
- **No mixed-purpose commits:** Separate formatting, renaming, or dependency upgrades from behavioral fixes.

## 3. Slice-Ordering Workflow

Warning: Freeze the slice plan and dependency order before editing code so concurrent branches do not collide on shared files.

1. List every domain, shared stateful primitive, and consumer surface the task touches.
2. Group changes into one-domain vertical slices and assign each slice an explicit owner path set.
3. Place shared stateful primitives, schemas, and contract types in Wave 1 (foundation).
4. Place consumer migrations and feature wiring in Wave 2 after Wave 1 merges.
5. Verify that every pair of parallel slices in the same wave has completely disjoint file sets.
6. Open, verify, and merge Wave 1 slices before rebasing or opening Wave 2 branches.

## 4. Copy-Paste Slice Plan Template

Record the slice graph in the tracking issue or design note before starting work:

```markdown
| Slice | Domain | Owned Paths | Depends On | Mode |
| :--- | :--- | :--- | :--- | :--- |
| S1 | Shared stateful primitive | `internal/store/**` | None | Sequential (Wave 1) |
| S2 | API consumer migration | `internal/api/**` | S1 | Parallel (Wave 2, disjoint) |
| S3 | CLI consumer migration | `cmd/cli/**` | S1 | Parallel (Wave 2, disjoint) |
```

## 5. Pre-PR Split Check

Run this check before opening any pull request:

1. Read `git diff --stat origin/main...HEAD` and group changed files by domain.
2. Confirm the diff serves one domain and has one clear acceptance boundary.
3. Confirm no consumer migration rides in the same PR as a new shared stateful primitive unless the slice is trivial and self-contained.
4. Split the branch into sequential or disjoint parallel slices when two or more independent domains appear.

## Failure Prevention

| Symptom | Check |
| :--- | :--- |
| Repeated review rejections on a medium-sized PR | Inspect changed paths for mixed domains; split into one-domain vertical slices. |
| Merge conflicts across concurrent branches | Audit owned paths for overlap; make parallel slices strictly disjoint or serialize them. |
| Consumer migration breaks during foundation review | Extract the shared stateful primitive into Wave 1 and defer consumer migrations to Wave 2. |
| Half-wired code lands and breaks the main branch | Verify each vertical slice compiles, passes all tests, and keeps invariants intact on its own. |
| Generated index or lockfile conflicts in parallel PRs | Keep shared index regeneration in one sequential slice or rebase after each merge. |
