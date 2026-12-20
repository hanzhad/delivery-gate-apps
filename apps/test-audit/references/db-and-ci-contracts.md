# Database Parity, Worker SAVEPOINT Resets & Selective CI Contracts

## 1. SQL Catalog DDL Parity & Database Tier Split

### Owned-Database Catalog Parity

- **Single parity gate:** Run one catalog-parity check per pipeline for repositories owning SQL migrations, ORM models, or generated query types. Compare migrated catalog tables (`information_schema`, `pg_catalog`, `sqlite_master`) against schema declarations and generated code to fail drift immediately.
- **DDL echo retirement:** Retire per-table and per-column DDL existence echoes from behavioral suites once catalog parity passes in CI.
- **Behavioral database scope:** Test constraints, query semantics, wire codecs, migration idempotency, and role grants. Use minimal row counts for edge and pagination invariants. Seed planner-realistic volumes with fresh `ANALYZE` statistics only for cost-based query-plan checks.

### External Read-Only Schema Parity

- **WARNING:** Never connect to live third-party or production read-only databases during default test runs or pull-request CI.
- **Offline snapshot verification:** Commit versioned upstream schema snapshots (DDL exports or catalog JSON manifests) to the repository. Validate all consumer table references, column types, and SQL queries offline against the snapshot. When a local engine matches the dialect, verify query execution and wire casts locally against the snapshot schema.

### Workload Classification (`T2-DML` vs `T3-Isolated`)

| Database Workload | Assigned Tier | Required Isolation & Boot Mechanism | Forbidden Pattern |
| :--- | :--- | :--- | :--- |
| Schema-immutable `SELECT`, `INSERT`, `UPDATE`, `DELETE`, and constraint errors | **`T2-DML`** | `1` seeded DB per parallel worker + per-case `SAVEPOINT` / `ROLLBACK` + memory reset. | Per-file cold `CREATE DATABASE` / `DROP DATABASE` or cold CLI process spawns. |
| Nested application `BEGIN` / `COMMIT` transactions | **`T2-DML`** | Harness savepoint depth counter (`SAVEPOINT sp_N` / `RELEASE SAVEPOINT sp_N`) inside outer worker transaction. | Promoting DML suites to per-file cold DB clones solely for nested transactions. |
| `CREATE` / `ALTER` / `DROP` DDL, migration replay, or role/RLS grant mutations | **`T3-Isolated`** | Binary template clone (`CREATE DATABASE ... TEMPLATE seed_db`) per suite or case. | Replaying all migrations or running `pg_dump` + SQL text reload per suite. |
| Cross-session `COMMIT` visibility, `LISTEN`/`NOTIFY`, pool exhaustion, or lock contention | **`T3-Isolated`** | Binary template clone with real commits (`deadlock_timeout` tuned to `20–50 ms` in test config). | Wrapping multi-connection visibility or lock checks inside outer rollback transactions. |
| Empty-cluster bootstrap, filesystem corruption, or crash recovery | **`T3-Isolated`** | Dedicated per-case cold engine instance on an isolated scratch directory. | Sharing a live worker cluster across destructive crash-recovery cases. |

## 2. Persistent Worker `SAVEPOINT` Reset Contracts

**WARNING:** Never add test-only transaction parameters or hooks to production function signatures. Inject the pinned worker connection through the existing repository adapter, dependency container, or driver seam.

### Universal Five-Step Worker Lifecycle

1. **Worker initialization (`1×` per worker):** Connect to one pre-migrated, fixture-seeded database dedicated to the worker slot (`test_w1..test_wN`).
2. **Case entry:** Verify the outer worker transaction, execute `SAVEPOINT case_root`, and reset fake clocks, environment overrides, and query counters.
3. **Zero-SQL guard:** Count executed SQL statements on the test driver handle. Fail any `T2-DML` suite that executes `0` SQL queries so pure suites demote to `T0`.
4. **Case teardown (`finally` / `Cleanup` / `Drop`):** Execute `ROLLBACK TO SAVEPOINT case_root` and `RELEASE SAVEPOINT case_root`. Clear in-memory singletons, static caches, event listeners, and pending timers.
5. **Protocol & memory recovery:** Roll back and reconnect once when driver errors abort transactions or worker memory hits recycle caps.

### Four-Stack Implementation Contracts (`TypeScript`, `PHP`, `Go`, `Rust`)

| Stack | Worker Topology | Pinned Connection & Nested `SAVEPOINT` Mechanism | In-Memory State Reset & Binary Hygiene |
| :--- | :--- | :--- | :--- |
| **TypeScript** | `Vitest` (`pool: 'forks'` or `'threads'`), `1` DB per `VITEST_POOL_ID`. | Acquire one `pg.PoolClient` (or SQLite handle) in `beforeAll` and enter `SAVEPOINT sp_0` per case. Map nested `BEGIN`/`COMMIT` calls to `SAVEPOINT sp_k` / `RELEASE SAVEPOINT sp_k`. Roll back `sp_0` in `afterEach`. | Clear DI container singletons, module caches, `vi.useRealTimers()`, and `vi.unstubAllEnvs()` in `afterEach`. |
| **PHP** | Persistent CLI worker pool (NDJSON/stdio loop or PHPUnit/Pest extension), `1` DB per worker token. | Keep PHP processes warm across files with one pinned `PDO` handle per worker. Override the test adapter's transaction methods with an integer savepoint counter (`SAVEPOINT sp_{depth}`). Roll back `sp_0` between suites. | Run reset callbacks for static properties, auth state, caches, and superglobals (`$_SERVER`, `$_ENV`) per suite. Recycle workers every `N` suites if extensions leak memory. |
| **Go** | `go test` package binary with `TestMain(m *testing.M)` cloning `1` template DB per package worker. | Open a `pgxpool` in `TestMain` and start `tx, _ := pool.Begin(ctx)` per test. Isolate subtests via `subTx, _ := tx.Begin(ctx)` (`pgx` emits nested `SAVEPOINT` statements). Register `t.Cleanup(func() { _ = subTx.Rollback(ctx) })`. | Avoid mutable package globals. Cancel per-test `context.Context` before `t.Cleanup` rolls back `subTx` so goroutines stop cleanly. |
| **Rust** | Consolidated integration crate (`tests/it/main.rs`) under `cargo nextest` or shared `OnceLock` pool. | Link one integration binary instead of dozens of `tests/*.rs` targets. Acquire a pooled `sqlx::PgConnection` in an outer `BEGIN` and issue `SAVEPOINT case_root` in a guard struct. Roll back `case_root` in async teardown and mark poisoned handles in `Drop`. | Reserve `#[sqlx::test]` fresh-DB creation strictly for `T3-Isolated` migration or commit suites. Isolate temp paths and clocks per case without `static mut` globals. |

## 3. Selective CI & Runner-Topology Contracts

### Merge-Base Diff Soundness

- **Verified merge-base diff:** Compute changed files strictly from `git diff --name-only <merge_base>..HEAD` on `pull_request` events.
- **Shallow-clone safety (`fetch-depth: 1`):** Use shallow checkouts to avoid history-clone delays, then fetch `<base_sha>` (`git fetch --no-tags --depth=1 origin <base_sha>`). Deepen bounded history only when `git merge-base` requires ancestor commits.
- **Fail-closed fallback (`full: true`):** Run all test legs when git diff fails, returns empty output, or hits an ancestry gap. Always run `full: true` on `merge_group`, `main`, release tags, and manual dispatches.

### Blast-Radius Path Mapping

| Changed Path Category | Required Selective `pull_request` Routing | Completeness Invariant |
| :--- | :--- | :--- |
| Leaf feature module, screen template, or domain test file | Run `T0` + `T1` + `always_on` smoke canaries + transitive union of mapped `T2-DML` and `T3-Isolated` domain suites. | Dynamic import or directory discovery absorbs new domain files without workflow YAML edits. |
| Shared core library, auth middleware, UI atom kit, or DB adapter | Run `T0` + `T1` + full dependent backend or browser tier leg. | Shared-module fan-out thresholds promote automatically to full leg execution. |
| SQL migrations, schema snapshots, or seed fixtures | Run catalog-parity gate + `100%` of `T2-DML` and `T3-Isolated` database suites. | Never skip unaffected domain DB suites when shared schema definitions change. |
| Root manifests, lockfiles, linter/compiler configs, test harnesses, `.github/workflows/**`, or unmapped paths | Set `full: true` and execute all default CI legs. | Dedicated `T0` completeness check fails CI if any tracked source or test directory lacks an impact-map rule. |

### Runner-Slot Concurrency & Stage Tiering

- **Zero slot serialization:** Route independent heavy legs (`T2-DML` backend vs `T3-Isolated` browser) onto distinct runner labels or concurrent slots. Pipeline wall-clock duration then equals `max(concurrent_legs)` instead of `sum(serialized_legs)`.
- **Single-execution preflights:** Run static analysis, architecture checks, typechecks, and production bundles once in `T0` or pass workspace artifacts. Export an explicit skip flag so `T2-DML` and `T3-Isolated` harnesses never repeat those preflights.
- **PR vs `merge_group` vs `nightly` split:**
  - `pull_request`: `T0` + `T1` (`< 5 ms` contracts) + affected `T2-DML`/`T3-Isolated` suites + `3–6` case fast canaries for strict flags or deploy scripts.
  - `merge_group` and release branches: `100%` full `T0`–`T3-Isolated` suites, full strict-flag matrices, and multi-world security sweeps.
  - Scheduled `nightly`: throughput benchmarks, fault-injection deployment rehearsals, and asynchronous pure-core mutation checks.
- **Stable branch-protection check names:** Emit identical status-check job names across selective and full runs. Finish `0`-suite selective jobs with a `< 5 s` no-op pass step.
