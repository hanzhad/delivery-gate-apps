# Contract-Verified Fakes, Zero-Boot Isolation, & Closed Tier 4 Exceptions

Keep Tier 1 and Tier 2 service tests below `1–5 ms` without trusting unverified mocks. Prove every in-memory fake against the same behavioral contract as the real adapter. Ban wall-clock sleeps, and restrict Tier 4 browser runs to a closed capability list.

---

## 1. Shared Fake-Conformance Contract Template

> [!WARNING]
> Never write Tier 1 or Tier 2 service tests against spy stubs or mocks that skip conformance checks. Exclude all fake implementations from production runtime bundles. Forbid live third-party network egress during conformance runs.

Follow four steps whenever a service crosses a database, queue, filesystem, or HTTP gateway boundary:

1. Declare a narrow domain port interface with explicit error variants for conflicts, missing records, and version mismatches.
2. Implement an in-memory fake under test-only paths.
3. Author one shared contract test factory parameterized by `makeAdapter()`.
4. Run that contract factory against the Tier 1 fake (`< 1 ms`) and the Tier 3 real adapter (`SAVEPOINT` worker).

Document any intentional divergence between the fake and production engine as an explicit assertion in the contract file.

### TypeScript Shared Contract Suite (`invoices/invoice-store.contract.ts`)

```typescript
import { afterEach, describe, expect, it } from "vitest";

export interface InvoiceRecord {
  readonly id: string;
  readonly externalKey: string;
  readonly amountCents: number;
  readonly version: number;
}

export class DuplicateKeyError extends Error {}
export class VersionConflictError extends Error {}

export interface InvoiceStore {
  insert(input: Omit<InvoiceRecord, "version">): Promise<InvoiceRecord>;
  findById(id: string): Promise<InvoiceRecord | null>;
  updateAmount(id: string, expectedVersion: number, amountCents: number): Promise<InvoiceRecord>;
  listPage(afterId: string | null, limit: number): Promise<readonly InvoiceRecord[]>;
}

export interface StoreHarness {
  readonly store: InvoiceStore;
  close(): Promise<void>;
}

export function defineInvoiceStoreContract(
  adapterName: string,
  makeHarness: () => Promise<StoreHarness>,
): void {
  describe(`InvoiceStore contract [${adapterName}]`, () => {
    let active: StoreHarness | null = null;

    afterEach(async () => {
      if (active) {
        await active.close();
        active = null;
      }
    });

    it("persists and loads a record by primary key", async () => {
      active = await makeHarness();
      const created = await active.store.insert({
        id: "inv_01",
        externalKey: "ext_100",
        amountCents: 4500,
      });
      expect(created.version).toBe(1);
      expect(await active.store.findById("inv_01")).toEqual(created);
      expect(await active.store.findById("inv_missing")).toBeNull();
    });

    it("rejects duplicate externalKey values with DuplicateKeyError", async () => {
      active = await makeHarness();
      await active.store.insert({ id: "inv_01", externalKey: "ext_dup", amountCents: 100 });
      await expect(
        active.store.insert({ id: "inv_02", externalKey: "ext_dup", amountCents: 200 }),
      ).rejects.toBeInstanceOf(DuplicateKeyError);
    });

    it("enforces optimistic concurrency on stale expectedVersion", async () => {
      active = await makeHarness();
      await active.store.insert({ id: "inv_01", externalKey: "ext_ver", amountCents: 100 });
      const updated = await active.store.updateAmount("inv_01", 1, 250);
      expect(updated.version).toBe(2);

      await expect(
        active.store.updateAmount("inv_01", 1, 900),
      ).rejects.toBeInstanceOf(VersionConflictError);
    });

    it("orders cursor pages deterministically by ascending id", async () => {
      active = await makeHarness();
      await active.store.insert({ id: "inv_03", externalKey: "k3", amountCents: 30 });
      await active.store.insert({ id: "inv_01", externalKey: "k1", amountCents: 10 });
      await active.store.insert({ id: "inv_02", externalKey: "k2", amountCents: 20 });

      const first = await active.store.listPage(null, 2);
      expect(first.map((r) => r.id)).toEqual(["inv_01", "inv_02"]);

      const second = await active.store.listPage("inv_02", 2);
      expect(second.map((r) => r.id)).toEqual(["inv_03"]);
    });
  });
}
```

### Binding Both Tier 1 Fake and Tier 3 `SAVEPOINT` Adapter

```typescript
// Tier 1 (< 1 ms, zero external boots): invoices/fake-invoice-store.test.ts
import { defineInvoiceStoreContract } from "./invoice-store.contract";
import { InMemoryInvoiceStore } from "./fake-invoice-store";

defineInvoiceStoreContract("InMemoryInvoiceStore", async () => ({
  store: new InMemoryInvoiceStore(),
  close: async () => {},
}));

// Tier 3 (persistent worker SAVEPOINT): invoices/pg-invoice-store.int.test.ts
import { defineInvoiceStoreContract } from "./invoice-store.contract";
import { acquireWorkerSavepointClient } from "../test/pg-worker";
import { PostgresInvoiceStore } from "./pg-invoice-store";

defineInvoiceStoreContract("PostgresInvoiceStore", async () => {
  const lease = await acquireWorkerSavepointClient();
  return {
    store: new PostgresInvoiceStore(lease.client),
    close: () => lease.rollbackSavepoint(),
  };
});
```

### Equivalent Contract Entrypoints in PHP, Go, and Rust

- **PHP (`PHPUnit` abstract contract):** Define `abstract class InvoiceStoreContractTestCase extends TestCase` with `abstract protected function makeStore(): InvoiceStore;`. Extend it in `InMemoryInvoiceStoreTest` (Tier 1) and `PdoInvoiceStoreTest` (Tier 3 `SAVEPOINT`).
- **Go (`testing.T` helper):** Export `func RunInvoiceStoreContract(t *testing.T, makeStore func(t *testing.T) InvoiceStore)` in `invoicetest`. Call it from `TestInMemoryStore` and `TestPostgresStore`.
- **Rust (generic test harness):** Export `pub async fn assert_invoice_store_contract<S, F, Fut>(make: F)` for `S: InvoiceStore`. Invoke it in both unit and `SAVEPOINT` integration tests.

---

## 2. Pure-Tier Zero-Boot, Clock Injection, & Worker `SAVEPOINT` Rules

> [!WARNING]
> Forbid `sleep`, `usleep`, `time.Sleep`, `tokio::time::sleep` on real clocks, and `setTimeout` waits in deterministic logic, retry, debounce, or expiry tests. Never assert wall-clock elapsed milliseconds inside behavioral test suites.

### Pure-Tier Zero-Boot Guard (Tier 1 & Tier 2)

Poison socket, subprocess, and database constructors in the Tier 1 and Tier 2 setup hook:

1. Fail teardown immediately if any database pool counter reports `openedConnections > 0` during a Tier 1 or Tier 2 run.
2. Replace global `fetch` or HTTP client transports in Tier 1/2 setup with a handler that throws `UnexpectedNetworkEgressError`.
3. Reset module singletons, environment overrides, and in-memory registries after every test case so shared workers leak zero state.

### Deterministic Clock & Scheduler Injection (Zero-Sleep Pattern)

Inject an explicit `Clock` interface into retry, rate-limit, and TTL services so backoffs execute in `< 0.1 ms`:

```typescript
export interface Clock {
  nowMs(): number;
  advanceAsync(ms: number): Promise<void>;
}

export class ManualClock implements Clock {
  private currentMs: number;
  public readonly recordedDelaysMs: number[] = [];

  constructor(initialEpochMs = 1_700_000_000_000) {
    this.currentMs = initialEpochMs;
  }

  nowMs(): number {
    return this.currentMs;
  }

  async advanceAsync(ms: number): Promise<void> {
    this.recordedDelaysMs.push(ms);
    this.currentMs += ms;
  }
}
```

Assert `expect(clock.recordedDelaysMs).toEqual([100, 200, 400])` and exact state transitions instead of sleeping `700 ms` on a CI worker.

### Tier 3 Persistent-Worker `SAVEPOINT` vs Isolated Boot Split

Separate stateful database suites by transaction semantics instead of cloning a physical database per file:

- **Schema-immutable DML suites (`SAVEPOINT` worker pool):** Open one pre-migrated database connection per worker process. Execute `SAVEPOINT test_case` before each test and `ROLLBACK TO SAVEPOINT test_case` plus application cache reset after each test.
- **Commit-boundary and DDL suites (isolated transaction or template clone):** Run commit-boundary suites without an outer rollback transaction. Use isolated transactions for `DEFERRABLE` constraints, `LISTEN/NOTIFY`, pool visibility, `deadlock_timeout`, role grants, and schema migrations.

---

## 3. Closed Browser & GPU Capability Exception Table (Tier 4 Cap)

> [!WARNING]
> Reject any new Tier 4 browser or GPU test unless its target defect requires a capability listed below. Never add N-route browser loops to check static HTML tags, titles, copy, CSRF inputs, or headers.

| Closed Tier 4 Capability | Applicable Stacks | Why Tier 2 Cannot Falsify It | Maximum Tier 4 Canary Scope | Mandatory Tier 0 / Tier 2 Replacement |
| :--- | :--- | :--- | :--- | :--- |
| **1. CSS layout geometry & viewport overflow** (`scrollWidth > clientWidth`, sticky occlusion, scroll-snap) | `TypeScript`, `PHP`, `Go` | Virtual DOMs and HTML parsers do not run browser Flexbox or Grid layout engines. | `1` pooled viewport sweep across representative breakpoints. | Verify landmarks, conditional slots, labels, and CTA counts in Tier 2 (`< 5 ms`). |
| **2. Client JS hydration & WebSocket DOM morphing** (`Livewire`, `HTMX` swap races, SPA history state) | `TypeScript`, `PHP`, `Go` | Server HTML parsers do not execute client bundles or WebSocket morph cycles. | `1` interaction canary per distinct client transport wiring. | Verify HTML payloads and `hx-*` attributes in Tier 2; verify reducers in Tier 1. |
| **3. Browser security enforcement & cross-origin auth** (live `CSP` blocking, `SameSite` cookies, OIDC/WebAuthn redirects) | `TypeScript`, `PHP`, `Go` | Only real browser engines enforce script-execution `CSP` blocks and cross-origin cookie jars. | `2–4` end-to-end auth and double-submit race flows. | Verify `Content-Security-Policy` headers, status codes, and CSRF fields across all routes in Tier 2. |
| **4. Custom GPU shaders, Canvas/WebGL, & OS portals** (`wgpu` fragment shaders, IME, native clipboard/tray) | `TypeScript`, `Rust` | Headless CPU harnesses (`happy-dom`, `egui_kittest`) skip GPU pipelines and OS window portals. | Targeted GPU shader or OS integration smoke test. | Verify `egui` CPU layout rects (`visual_rect <= clip_rect`), font `glyph_id != 0`, and `AccessKit` trees in Tier 2. |
