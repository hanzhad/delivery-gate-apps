# Triage Ledger Schema, Dispositions & Wave Checklists

## 1. Upfront Baseline & Meta-Guard Inventory

**WARNING:** Record all baseline telemetry and triage ledgers outside the repository checkout before modifying any test or workflow file.

Collect three inventories before assigning file dispositions or rollout waves:

1. **Runner-slot & critical-path profile:** List every runner pool label, slot count, CPU/RAM capacity, job queue wait time, and idle window. Record exact wall-clock seconds for checkout, provisioning, static checks, bundle builds, and runner steps on the critical path.
2. **Duplicate preflight & stage audit:** Locate static checks, typechecks, bundlers, and seeders invoked repeatedly inside test runners or browser wrappers. Identify benchmarks, deployment rehearsals, multi-world security sweeps, and duplicate flag reruns executing on every `pull_request`.
3. **Self-referential meta-guard map:** Discover all repository rules that constrain test reorganization:
   - File line-count caps, AST rule registries, and retired-selector lists.
   - Suite capability maps, hardcoded file manifests, and test-harness self-tests.
   - Assertion-count floors, monotonic quarantine lists, and merge-gate role policies.
   - In-process harness boundaries (`jsdom`/`happy-dom` zero-box layout blindness vs `egui_kittest` CPU glyph geometry).

## 2. Copy-Paste Triage Ledger Schema (JSONL & TSV)

Cover `100%` of tracked test files in the audited scope without filename guessing or truncation. Read the setup calls, fixtures, and assertions inside every file body before writing its ledger entry.

### Required Fields

| Field | Allowed Values / Type | Contract |
| :--- | :--- | :--- |
| `path` | Repo-relative POSIX string | Exact tracked test file path. |
| `current_tier` | `T0`, `T1`, `T2-DML`, `T3-Isolated`, `ORPHAN` | Observed runtime tier today based on actual boots in code. |
| `target_tier` | `T0`, `T1`, `T2-DML`, `T3-Isolated`, `NONE` | Target runtime tier after disposition (`NONE` only for `DELETE`/`RESCUE+DELETE`). |
| `ci_stage` | `pr_always`, `pr_affected`, `merge_group`, `nightly`, `none` | Pipeline trigger stage after Wave 0/1 routing. |
| `disposition` | One of the `11` canonical verbs below | Primary overhaul action for the file. |
| `wave` | `W0`, `W1`, `W2`, `W3`, `W4`, `SKIP` | Assigned execution wave (`SKIP` for `KEEP` or `PARK`). |
| `wall_ms` | Integer milliseconds | Measured per-file duration in baseline CI (`0` if `ORPHAN`). |
| `ext_boots` | String (`db:N,http:N,browser:N,proc:N`) | External runtime boots triggered by this file today. |
| `evidence` | Concise file-body citation | Line ranges citing boot helpers, mocks, sleeps, and assertion targets. |
| `replacement_or_target` | Path(s), rule ID, or `in-place` | Replacement static rule, parity check, or split target paths. |
| `meta_guards` | Comma-separated IDs or `none` | Repository meta-guards that reference or cap this file. |

### Copy-Paste JSONL Template (`ledger.jsonl`)

```jsonl
{"path":"tests/e2e/auth-contracts.spec.ts","current_tier":"T3-Isolated","target_tier":"T1","ci_stage":"pr_always","disposition":"SPLIT","wave":"W3","wall_ms":148000,"ext_boots":"db:1,http:1,browser:1,proc:0","evidence":"L18-L210 runs 68 static HTML/CSP assertions in Chromium; L212-L265 tests 4 OAuth/TOTP redirects","replacement_or_target":"tests/contracts/auth-html-csp.test.ts (T1 DEMOTE-INPROC) + tests/e2e/auth-flows.spec.ts (T3-Isolated)","meta_guards":"capability-map.json"}
{"path":"tests/e2e/admin-routes-sweep.spec.ts","current_tier":"T3-Isolated","target_tier":"T1","ci_stage":"pr_affected","disposition":"DEMOTE-INPROC","wave":"W2","wall_ms":96000,"ext_boots":"db:1,http:1,browser:1,proc:0","evidence":"L12-L140 visits 38 setup routes asserting h1, breadcrumbs, and ARIA labels against static payloads","replacement_or_target":"tests/ui/admin-routes-a11y.test.ts (recorded-contract semantic tree snapshot, <5ms/route)","meta_guards":"capability-map.json,max-lines-350"}
{"path":"tests/integration/invoice_ledger_test.php","current_tier":"T3-Isolated","target_tier":"T2-DML","ci_stage":"pr_affected","disposition":"SLIM","wave":"W1","wall_ms":9200,"ext_boots":"db:1,http:0,browser:0,proc:1","evidence":"L9 boots cold PHP process + CREATE/DROP DATABASE for 24 schema-immutable DML assertions","replacement_or_target":"in-place (persistent worker pool + SAVEPOINT rollback + static singleton reset)","meta_guards":"none"}
{"path":"tests/unit/no_raw_dom_scan_test.go","current_tier":"T0","target_tier":"NONE","ci_stage":"none","disposition":"RESCUE+DELETE","wave":"W2","wall_ms":410,"ext_boots":"db:0,http:0,browser:0,proc:0","evidence":"L14-L58 scans templates with regex strings instead of AST parser","replacement_or_target":"cmd/archlint/zone_lock.go (verified with positive and negative fixtures in W0)","meta_guards":"none"}
{"path":"crates/storage/tests/rehearsal_bench.rs","current_tier":"T3-Isolated","target_tier":"T3-Isolated","ci_stage":"merge_group","disposition":"SLIM","wave":"W1","wall_ms":113000,"ext_boots":"db:2,http:0,browser:0,proc:4","evidence":"L22-L190 runs 100k-row throughput benchmark and backup rehearsal on every PR","replacement_or_target":"tests/it/rehearsal_canary.rs (4-case PR canary) + full suite on merge_group/nightly","meta_guards":"harness-selftest"}
```

### Copy-Paste TSV Template (`ledger.tsv`)

```tsv
path	current_tier	target_tier	ci_stage	disposition	wave	wall_ms	ext_boots	evidence	replacement_or_target	meta_guards
tests/e2e/auth-contracts.spec.ts	T3-Isolated	T1	pr_always	SPLIT	W3	148000	db:1,http:1,browser:1,proc:0	L18-L210 static HTML/CSP in browser; L212-L265 4 OAuth flows	tests/contracts/auth-html-csp.test.ts + tests/e2e/auth-flows.spec.ts	capability-map.json
tests/integration/invoice_ledger_test.php	T3-Isolated	T2-DML	pr_affected	SLIM	W1	9200	db:1,http:0,browser:0,proc:1	L9 cold CREATE/DROP DATABASE for 24 DML cases	in-place (persistent SAVEPOINT worker)	none
```

## 3. Canonical Disposition Verbs (`11` Verbs)

| Verb | Assign When | Mandatory Proof or Target Action | Forbidden Misuse |
| :--- | :--- | :--- | :--- |
| **`STRENGTHEN`** | Assertions check tautologies (`expect(true).toBe(true)`), existence-only matchers, mirror oracles, unanchored snapshots, bilateral blind mocks, permissive CLI lambdas, clean-room `TempDir` locks, single-tick loops, silent non-root `t.Skip`, or omit error rollback and `release.yml` binary smoke gates. | Replace with literal oracles, shared `Run*Contract` suites (`DisallowUnknownFields`), `L - 1 / L / L + 1` & dirty-state matrices, injected UID/FS seams, multi-tick rollback assertions, and `needs: verify` + `SMOKE_BIN` gates. | Marking vacuous or `t.Skip`-blind suites `KEEP` because they run fast. |
| **`RESCUE+DELETE`** | File mixes redundant scans or slow checks with one unique live invariant. | Land the rescued invariant in a static rule or `T0`/`T1` suite before deleting the file. | Deleting the file first and deferring the replacement check. |
| **`DELETE`** | `100%` of assertions duplicate an active static gate, SQL parity check, or canonical test, or target dead code. | Cite the exact check ID, parity test path, or dead-code removal commit in `replacement_or_target`. | Deleting unverified coverage to shrink CI time. |
| **`DEMOTE-PURE`** | Pure domain, parser, math, or state logic boots a database, server, subprocess, or browser. | Rewire imports to invoke pure functions directly in `T0` with `0` external boots. | Adding test-only flags to production function signatures. |
| **`DEMOTE-INPROC`** | Browser or TCP suites test HTML markup, HTTP headers/CSP, wire snapshots, or recorded-contract UI accessibility trees. | Render in memory (`T1`, `< 5 ms`/case) using SSR/DOM parsers or headless CPU harnesses (`egui_kittest`, `TestBackend`). | Using `jsdom` or `happy-dom` to claim proof of CSS Flexbox or Grid overflow. |
| **`SPLIT`** | One file mixes `T3-Isolated` browser or DDL checks with `T0` logic, `T1` API/HTML matrices, or `T2-DML` queries. | Partition into tier-pure files. Apply `DEMOTE-PURE` or `DEMOTE-INPROC` to extracted blocks. | Defaulting mixed files to `KEEP` because one sub-block needs a browser or DDL. |
| **`SLIM`** | Tier membership holds, yet execution wastes time on cold DB clones, `sleep()` calls, reloads, or PR benchmark sweeps. | Move `T2-DML` suites to `SAVEPOINT` workers, strip sleeps, shrink datasets, or shift sweeps to `merge_group` with PR canaries. | Wrapping commit-visibility or lock-contention tests inside `SAVEPOINT` rollbacks. |
| **`CONSOLIDATE`** | Multiple `T3-Isolated` files repeatedly boot or navigate the same multi-route setup flow for disjoint assertions. | Merge overlapping sweeps into one canonical pass. Update line-cap and capability meta-guards atomically. | Merging fast `T0` or `T1` domain files into monoliths for cosmetic file counts. |
| **`QUARANTINE`** | Suite flakes or leaks global or module state across shared workers and blocks wave delivery. | Isolate behind a monotonic CI ratchet recording `defect_cause` and a falsifiable `exit_condition`. | Adding new entries without fixing state leaks or hiding deterministic failures. |
| **`KEEP`** | File is tier-pure, falsifies real defects, uses minimal datasets, amortizes boots, and holds zero lower-tier blocks. | Record file-body evidence confirming zero mixed-tier bloat. | Applying `KEEP` as a fallback to avoid splitting large files. |
| **`PARK`** | Module has zero commits in the declared git lookback window or carries an active deprecation notice. | Cite git log lookback evidence or deprecation ticket. Leave existing checks untouched until cutover. | Refactoring tests for legacy modules scheduled for deletion. |

## 4. Wave `0`–`4` Sequencing & Wall-Clock Gate Checklist

**WARNING:** When baseline CI exceeds `15` minutes, run Wave `0` first so subsequent wave PRs finish in minutes. Mark inapplicable waves `SKIPPED` with baseline evidence on small repositories.

| Wave | Scope & Dispositions Executed | Mandatory Entry Criteria | Exit Gate (Wall-Clock + Boots + Invariants) |
| :--- | :--- | :--- | :--- |
| **`W0` Fast-Feedback CI & Enablers** | Parallelize serialized runner-pool legs and deduplicate preflight builds. Enforce `fetch-depth: 1`, pre-baked images, selective `pull_request` routing, and `release.yml` `needs: verify` + `SMOKE_BIN` smoke gates. Land Tier 0 AST boundary and test-hygiene linters (`sleep`, weak matchers, silent `t.Skip`, active-language `Getenv` segregation), SQL catalog parity checks, orphan wiring, and meta-guard maps. | Baseline step profile and `100%` scoped ledger complete. | Zero runner-slot queue serialization and `0` duplicate preflights. Selective PR routing preserves status-check names. `release.yml` blocks unverified publishes, and positive/negative fixtures verify static rules. |
| **`W1` Persistent DB Workers & Stage Tiering** | Move schema-immutable `T2-DML` suites to persistent worker `SAVEPOINT` pools (`SLIM`). Switch `T3-Isolated` DDL suites from SQL dumps to binary template-DB clones. Shift benchmarks, deploy rehearsals, and duplicate flag sweeps to `merge_group`/nightly with PR canaries. | `W0` catalog parity and selective CI active. Worker reset hooks pass leak fixtures. | Cold DB `CREATE`/`DROP` count matches `T3-Isolated` count only. Runtime `0`-query guard rejects pure suites in `T2-DML`. Backend leg meets wall-clock target. |
| **`W2` Pure & In-Process (`< 5 ms`) Demotions** | Execute `DEMOTE-PURE` (`-> T0`) and `DEMOTE-INPROC` (`-> T1` HTML/CSP and semantic snapshots). Execute `RESCUE+DELETE` on source scans, `DELETE` duplicates, and remove deterministic sleeps. | Replacement `W0` static rules, fake-conformance checks, and `T1` harnesses pass. | Zero external runtime boots in `T0` and `T1`. Passing enabler checks cover `100%` of deleted assertions. Critical-path wall-clock drops monotonically. |
| **`W3` Mixed-Suite `SPLIT` & Runtime Decoupling** | Execute `SPLIT` on mixed UI+API, browser+HTML, and cross-language subprocess files. Move extracted API/HTML probes to `T1`/`T2-DML` and subprocess checks to native `T0` workers. Keep only closed browser/DDL exceptions in `T3-Isolated`. | `T1` and `T2-DML` harnesses stable from `W1`–`W2`. Affected meta-guards listed per slice. | Zero pure-API or static-HTML matrices run inside browser harnesses. Zero backend suites spawn browsers. Disjoint parallel domain PRs pass discovery guards. |
| **`W4` Stateful `CONSOLIDATE` & Ratchet Locks** | Collapse redundant multi-route browser sweeps into one canonical sweep (`CONSOLIDATE`). Update file-line caps, capability maps, and runner self-tests atomically. Lock runtime boot ratchets and shrink `QUARANTINE` lists. | `W2`–`W3` demotions and splits merged on disjoint paths. | Full `merge_group` and scoped `pull_request` wall-clock durations hit target budgets. Zero orphaned test files remain. Boot and quarantine ratchets enforce caps in CI. |

### Per-Wave Gate Verification Checklist

Verify all five checks before marking any wave complete:

- [ ] **Critical-path wall-clock delta:** Record `before_sec -> after_sec` for full `merge_group` critical-path slots and scoped `pull_request` runs.
- [ ] **Queue & preflight hygiene:** Confirm `0` runner-slot serialization delays and `1` execution per static check, typecheck, and bundle build.
- [ ] **External boot delta:** Record `before_boots -> after_boots` across cold DB creates, worker DB handles, HTTP servers, and browser launches.
- [ ] **Zero-gap coverage & discovery:** Confirm `0` orphaned test files, `0` unverified assertion deletions, and `100%` status-check name continuity.
- [ ] **Meta-guard synchronization:** Confirm line-count caps, capability maps, runner self-tests, and assertion or quarantine ratchets pass without bypasses.
