---
name: test-audit
description: >-
  Audits existing test suites and CI pipelines to specify behavior-preserving
  overhauls across any stack. Use when auditing, triaging, slimming, or
  reorganizing slow, coupled, vacuous, or redundant tests, or verifying an
  overhaul plan. Don't use for authoring new feature or UI tests (use
  fast-tests) or configuring UI component Zone A/B linters (use
  ui-architecture).
---

# Test-Suite & CI Audit Contract

## Problem

Test suites degrade when assertions check tautologies, duplicate static rules, or boot external runtimes for in-process contracts. CI pipelines stall when jobs serialize on single runner pools, repeat preflights, or clone cold databases per file. Naive cleanups drop boundary proofs, break repository meta-guards, or orphan test files. External runtime boots start databases, network servers, containers, daemons, or browsers. This contract defines verifiable invariants for a forensic audit and staged overhaul of tests and CI.

## Hard Boundaries

- **WARNING:** Do not modify repository files during an audit unless the user orders changes.
- **WARNING:** Write audit reports, baselines, and ledgers outside the repository checkout.
- **WARNING:** Never delete an assertion until a static check, contract suite, or test proves that invariant.
- **WARNING:** Never wrap commit constraints, notifications, pool visibility, or lock contention inside outer rollbacks.
- **WARNING:** Never classify or delete a test file from its filename alone.
- Forbid sleep delays and wall-clock assertions in deterministic logic. Measure wall-clock seconds at CI steps and wave gates.
- Enforce zero arbitrary quotas on test counts, coverage percentages, or dataset rows.
- Never add test-only parameters, counters, or hooks to production signatures, public APIs, or schemas.
- Exclude test-only fakes from production bundles. Forbid live network egress to third-party services in default runs.
- Never overwrite shared build directories inside active suites or add tools alien to the stack.
- Assign `PARK` to untargeted legacy modules with zero recent commits or deprecation notices. Skip modules under cutover.

## Runtime Tiers & Disposition Decision Table

| Tier | Target Scope | Boot & Reset Budget | Primary Disposition |
| :--- | :--- | :--- | :--- |
| **`T0` Pure & Static** | Pure logic, parsers, validators, reducers, and AST or import rules. | `0` boots; shared workers. | `DEMOTE-PURE` on DB/HTTP boots; `RESCUE+DELETE` on scans. |
| **`T1` In-Process Contracts** | HTTP, HTML, header, or CSP renders and recorded-contract DOM, SSR, or accessibility snapshots (`< 5 ms`/case). | `0` boots; zero TCP ports, subprocesses, or browsers. | `DEMOTE-INPROC` for browser/TCP HTML matrices and UI sweeps. |
| **`T2-DML` Persistent DB** | Schema-immutable SQL queries, constraints, codecs, and state transitions. | `1` DB per worker; per-case `SAVEPOINT`/`ROLLBACK` + memory reset. | `SLIM` cold DB `CREATE`/`DROP` cycles into `SAVEPOINT` workers. |
| **`T3-Isolated` Runtime & Browser** | Migrations, DDL, roles, `COMMIT` or lock visibility, crash recovery, signals, and closed browser checks. | Template-DB clone or shared browser server; cold boot if destructive. | `SPLIT` mixed UI+API or DDL+DML files; `KEEP` irreducible cases. |

- **WARNING:** Never default mixed UI+API or DDL+DML files to `KEEP`; apply `SPLIT` plus `DEMOTE-INPROC` or `DEMOTE-PURE`.
- Read [references/ledger-and-waves.md](references/ledger-and-waves.md) for the JSONL/TSV ledger schema, `11` disposition verbs, and Wave `0`–`4` gates.
- Read [references/db-and-ci-contracts.md](references/db-and-ci-contracts.md) for SQL catalog parity, four-stack `SAVEPOINT` resets, and selective CI rules.

## Acceptance Criteria

### 1. Runtime Fidelity & Suite Quality

- **Defect falsification:** Map entrypoints and cross-package seams against active tests to expose blind spots. Assign `STRENGTHEN` instead of `KEEP` to vacuous suites: mirror oracles, existence-only matchers, unanchored snapshots, bilateral blind mocks, permissive CLI closures, clean-room-only `TempDir` lock tests, single-tick state loops, and silent non-root `t.Skip` calls.
- **Static invariants:** Enforce layer borders statically. Forbid production-module imports of test paths (`tests/`, `__tests__/`, `*.test.*`, `*.spec.*`), excluding documented dev-mocks. Verify custom rules with minimal positive and negative fixtures, then retire source scans (`RESCUE+DELETE`). Retain runtime and golden checks for configs, manifests, timeouts, and wire formats.
- **In-process contracts (`T1`):** Verify HTML, headers, CSP rules, and UI accessibility trees in memory (`< 5 ms`/case). Restrict browsers to CSS overflow geometry, client hydration, cross-origin redirects, Service Workers, and GPU shaders.
- **Database split (`T2-DML` vs `T3-Isolated`):** Verify SQL catalog parity once per pipeline (see [references/db-and-ci-contracts.md](references/db-and-ci-contracts.md)). Retire per-table DDL echoes once parity passes. Forbid per-file cold DB `CREATE`/`DROP` cycles on DML suites; run `T2-DML` in persistent `SAVEPOINT` workers with memory reset. Reserve template-DB clones for DDL, roles, pool visibility, and commit constraints without SQL dump reloads.
- **Fakes, datasets & hygiene:** Verify fakes offline against local engines, wire fixtures, or schema snapshots. Match dataset sizes to the invariant. Never stall event loops with synchronous subprocesses or leak globals, singletons, clocks, or timers.

### 2. Fast-Feedback CI & Wave Sequencing

- **Meta-guard discovery:** Inventory self-referential guards upfront: line caps, capability maps, runner self-tests, assertion or quarantine ratchets, and merge gates. Verify AST meta-guards parse the active implementation language after ports (retire stale `.py`-only scans over `.go` or `.rs` code), and update affected meta-guards atomically inside the wave that modifies guarded files.
- **Wave 0 fast-feedback (`> 15 min` baseline):** When baseline CI exceeds `15` minutes, run Wave 0 before domain slimming waves. Eliminate runner-slot queue serialization, deduplicate static or bundle preflights in test harnesses, and activate selective `pull_request` routing.
- **CI provisioning, stage tiering & release gates:** Route concurrent heavy legs across idle runner pools instead of queuing on one label. Enforce `fetch-depth: 1` checkouts, pre-baked DB and browser images, and single typecheck runs. Gate every `release.yml` publish or image job on `needs: verify` plus a fast compiled-binary smoke execution (`SMOKE_BIN`). Move benchmarks, deploy rehearsals, multi-world sweeps, and duplicate flag matrices to `merge_group` or nightly runs with PR canaries.
- **Enabler-first & discovery safety:** Pass replacement static checks, parity anchors, or contract suites before removing old assertions. Keep parallel slices on disjoint paths. Map `100%` of tracked test files to one tier with zero orphans, stable check names, and monotonic quarantine ratchets.

### 3. Audit Deliverables & Wall-Clock Gates

- **Profiled baseline & ledger:** Profile runner slots, meta-guards, critical-path step seconds, queue waits, duplicate preflights, and boot counts. Write a `100%` scoped JSONL or TSV ledger outside the repository with file-body evidence (see [references/ledger-and-waves.md](references/ledger-and-waves.md)).
- **Wall-clock wave gates:** Report disposition counts and bottlenecks inline. Gate every wave by critical-path slot wall-clock seconds and boot counts.

## Common Audit Traps

| Symptom | Check |
| :--- | :--- |
| `70%+` of audited files receive `KEEP` | Split mixed files bundling `T0`/`T1` checks with one DB or browser case via `SPLIT` and `DEMOTE-INPROC`. |
| CI stays `> 20 min` after cutting DB boots | Remove runner-slot queue serialization, duplicate E2E preflights, and per-job package or browser installs. |
| Wave PRs stall on `45+ min` CI retries | Run Wave 0 first to activate selective `pull_request` routing and concurrent runner legs. |
| DML suites take `5–10 s` per file | Replace per-file process spawns and cold `CREATE`/`DROP DATABASE` cycles with persistent `SAVEPOINT` workers. |
| In-process DOM tests miss CSS overflow | `jsdom` and `happy-dom` lack layout boxes. Keep one slim browser geometry pass or `egui_kittest` check. |
| Consolidation wave breaks repository gate | Inventory line caps, capability maps, runner self-tests, and assertion ratchets upfront; update them atomically. |
| Green suite ships broken release or skips `EACCES` | Audit `release.yml` for `needs: verify` + binary smoke, ban silent non-root `t.Skip`, and mark blind mocks `STRENGTHEN`. |
