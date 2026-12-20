---
name: fast-tests
description: >-
  Authors defect-falsifying millisecond zero-boot tests, boundary matrices,
  in-process semantic snapshots, and contract-verified fakes across TypeScript,
  PHP, Go, and Rust. Use when writing new unit, service, CLI, HTTP, template, or
  UI tests, hardening vacuous assertions, or replacing browser checks with < 5
  ms snapshots. Don't use for existing-suite audits (use test-audit), Zone A/B
  UI linters (use ui-architecture), or Stitch redesign waves (use ui-delivery).
---

# Fast Tests

Verify every behavior at the lowest execution tier that falsifies real production defects. Pair sub-5-millisecond in-memory execution with independent literal oracles, seam proofs, boundary matrices, and diff-mutant checks so green suites never ship broken integrations.

## 5-Tier Verification Decision Table

Route every check to the lowest tier in this table before writing test code.

| Verification Tier | Budget | Defects Falsified | Execution Boundary |
| :--- | :--- | :--- | :--- |
| **Tier 0 Static AST < 50 ms** | `< 50 ms` | Layer imports, raw UI tags, forbidden APIs, test `sleep` calls, weak matchers, silent `skip`. | Enforce in compiler or AST linter. Never scan source files inside unit or browser tests. |
| **Tier 1 Pure Logic < 1 ms** | `< 1 ms` | Domain math, BVA limits, multi-tick state machines, reducers, service flows on verified fakes. | Start zero processes, sockets, databases, or timers. Inject deterministic clocks, UIDs, and FS seams. |
| **Tier 2 In-Process Seam / Snapshot < 5 ms** | `< 5 ms` | Wire schemas (`DisallowUnknownFields`), cross-slice field propagation, HTTP/CSP, ARIA/AccessKit trees. | Dispatch handlers, `io.Pipe` streams, and UI trees in memory without TCP ports or browsers. |
| **Tier 3 Persistent-Worker Stateful / Binary Smoke** | `5–50 ms` | SQL constraints, `SAVEPOINT` rollbacks, dirty `.lock` recovery, pipe `EOF` holds, `TestMain` CLI smoke. | Reuse one worker DB handle with `SAVEPOINT` or one `TestMain`-built binary (`SMOKE_BIN`). |
| **Tier 4 Closed Browser/Infra Canary** | `0.5–5 s` | CSS viewport overflow, GPU shaders, WebSocket morphing, container privdrop, cross-origin OAuth. | Restrict to the closed capability table. Forbid multi-route HTML, copy, or header sweeps. |

## Four-Stack Summary Adapter Matrix

| Stack | Tier 0 Test-Hygiene AST Lock | Tier 1 & Tier 2 Harness (`0` Boots) | Semantic Snapshot (`< 5 ms`) | Tier 3 Stateful & Binary Smoke |
| :--- | :--- | :--- | :--- | :--- |
| **TypeScript** | `ESLint` bans test `setTimeout`, weak matchers, `.skip`, and unverified `vi.mock` | `Vitest` (`pool: 'threads'`) + `happy-dom` or SSR `renderToString` | `dom-accessibility-api` ARIA tree + `vitest-axe` | Worker SQL `SAVEPOINT` + once-built CLI entry harness |
| **PHP** | `PHPStan` / Arch rules ban `sleep`, `markTestSkipped`, and `assertNotNull`-only cases | `PHPUnit` / `Pest` + `Blade::render()`, `$twig->render()`, or kernel `handle()` | PHP 8.4 `Dom\HTMLDocument` / `DomCrawler` text snapshot | Persistent worker PDO `SAVEPOINT`; clone only for DDL |
| **Go** | `go/analysis` bans unit `time.Sleep`, non-env `t.Skip`, and unapproved `os.Getenv` | `go test` + `io.Pipe`, `templ`, `html/template`, or `httptest.NewRecorder()` | `golang.org/x/net/html` landmark tree + `testdata/*.snap` | Shared `sql.Tx` `SAVEPOINT` + `TestMain` `SMOKE_BIN` |
| **Rust** | `clippy.toml` bans unit `thread::sleep` and unscoped `#[ignore]` | `cargo test` + `egui_kittest`, `ratatui` `TestBackend`, or `askama`/`maud` | `AccessKit` tree + `FullOutput.shapes` + `glyph_id != 0` + `insta` | Worker transaction `SAVEPOINT` + `CARGO_BIN_EXE_*` smoke |

## Seven Defect-Falsification Laws (Anti-Vacuity Gate)

Warning: Fast execution proves nothing when assertions echo mocks or happy paths. Enforce all seven laws from [references/fault-falsification.md](references/fault-falsification.md):

1. **Independent Literal Oracles & Anchored Snapshots:** Write hand-computed literal expectations. Never call production helpers or constants to compute `want`, reject `status == 200` or `toBeDefined()`-only checks, and pair every new snapshot with an explicit literal invariant assertion.
2. **Zero Bilateral Blind Mocks (`Run*Contract`):** Never let producer and consumer packages invent separate wire JSON stubs. Decode golden wire frames with strict schema checks (`DisallowUnknownFields`, `additionalProperties: false`) in one shared contract suite across fake and real adapters.
3. **Cross-Slice Seam & CLI Arity Proof:** Test every vertical PR slice across its real in-memory seam (`raw bytes + manifest -> caller -> core -> recording fake`), asserting full field propagation and `ctx` deadline budgets. Validate CLI flag arity and `stdin EOF` pipe lifecycles instead of permissive `Runner(cmd)` closures.
4. **Boundary, Dirty-World & Hostile Byte Matrix:** Probe `L - 1`, `L`, and `L + 1` limits, empty and duplicate inputs, dirty `TempDir` artifacts (`1`-byte legacy `.lock` files, real Unix sockets, injected `ENOSPC`/`EACCES` UID seams without `root` or `t.Skip`), `UTF-8 BOM`, `CRLF`, `MaxInt64` frame lengths, and HTTP `500` `stderr` secret redaction.
5. **Multi-Tick State & Failure Atomicity:** Drive state machines across `3–4` consecutive transitions (fatal error -> `304`/retry -> config reload -> canceled `ctx` token writeback). After every expected error, assert persisted records, queues, and files remain unchanged.
6. **Five-Mutant Diff Check:** Verify assertions fail against five mutants on changed lines: `<` vs `<=`, dropped field or callback wiring, inverted guard, early nil/default return, and swallowed error.
7. **Once-Built Binary & Release Smoke (`TestMain`):** Build CLI binaries once in `TestMain` (or accept `SMOKE_BIN` in `release.yml` behind `needs: verify`) and run headless `--version` and `stdio`/`IPC` round-trips.

## Authoring Procedure

Warning: Never add test-only parameters or hooks to production public signatures, never use wall-clock `sleep` or duration assertions in Tiers `0`–`2`, and never wrap commit-visibility checks inside outer rollbacks.

1. State the exact production fault to falsify and choose the lowest tier from the decision table.
2. Lock static bans (`sleep`, weak matchers, raw tags, forbidden imports) in Tier 0 AST linters (`< 50 ms`).
3. Bind external boundaries through contract-verified fakes (`references/fakes-and-e2e-cap.md`) and injected clocks or FS/UID seams.
4. Encode `L - 1 / L / L + 1` boundaries, dirty-state inputs, multi-tick transitions, and rollback checks in one table-driven matrix (`references/fault-falsification.md`).
5. Project UI or HTML output into anchored `< 5 ms` semantic snapshots (`references/stack-snapshots.md`) and verify the five diff mutants fail.

## Table-Driven Boundary & Parity Template

```typescript
import { describe, expect, it } from "vitest";
import { applyQuota } from "./quota";

const CASES = [
  { id: "below-limit L-1", used: 99, add: 1, ok: true, nextUsed: 100 },
  { id: "exact-limit L", used: 100, add: 0, ok: true, nextUsed: 100 },
  { id: "over-limit L+1 rolls back", used: 100, add: 1, ok: false, nextUsed: 100 },
  { id: "negative input rejected", used: 40, add: -5, ok: false, nextUsed: 40 },
] as const;

describe("quota boundary and failure atomicity", () => {
  it.each(CASES)("handles $id in < 1 ms", (tc) => {
    const state = { used: tc.used };
    const res = applyQuota(state, tc.add, 100);
    expect(res.ok).toBe(tc.ok);
    expect(state.used).toBe(tc.nextUsed); // atomicity: unchanged on refusal
  });
});
```

## On-Demand References

- Read [references/fault-falsification.md](references/fault-falsification.md) for Tier 0 test-hygiene linters, four-stack BVA/dirty-state/seam/binary-smoke templates, anti-vacuity diffs, and single-file mutation checks.
- Read [references/stack-snapshots.md](references/stack-snapshots.md) for copy-paste `< 5 ms` render and semantic snapshot harnesses in `TypeScript`, `PHP`, `Go`, and `Rust`.
- Read [references/fakes-and-e2e-cap.md](references/fakes-and-e2e-cap.md) for shared `Run*Contract` fake conformance, `ManualClock` patterns, and the closed Tier 4 exception table.

## Failure-Prevention Lookup (`Symptom | Check`)

| Symptom | Check |
| :--- | :--- |
| Green unit suite ships broken wire payloads or missing callbacks | Replace bilateral mocks with an `io.Pipe` seam test decoding real manifests via `DisallowUnknownFields`. |
| First-run snapshot or helper formula passes a buggy render | Add a hand-computed literal assertion alongside the snapshot and delete production-helper calls from `want`. |
| Subprocess fails in production with `EOF`, BOM, or bad CLI flags | Validate flag arity, feed `0xEF 0xBB 0xBF` BOM bytes, and test `stdin` hold-until-response in [references/fault-falsification.md](references/fault-falsification.md). |
| Non-root Linux CI skips permission tests (`t.Skip`) and misses `EACCES` | Inject narrow `StatUID`/`Geteuid`/`Lstat` seams to test multi-UID `EACCES` and `ENOSPC` matrices in `< 1 ms` without `root`. |
| Upgrade hangs on legacy `.lock` files or retry loops spin forever | Seed `0`/`1`-byte corrupt locks and run `3–4` ticks across `304`, reload, and canceled `ctx` transitions. |
| Release workflow ships an untested or broken binary | Build once via `TestMain` / `SMOKE_BIN` and block `release.yml` publish jobs with `needs: verify`. |
