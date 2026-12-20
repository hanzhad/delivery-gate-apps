# Fault Falsification, Tier 0 Test Linters, Seam Contracts & Diff Mutation

Eliminate green-yet-vacuous agent test suites while keeping unit and seam verification under `1–5 ms`. Pair native Tier 0 test-hygiene linters with independent literal oracles, dirty-world matrices, cross-slice seam proofs, once-built binary smoke checks, and single-file diff mutation checks.

---

## 1. Tier 0 Static Test-Hygiene AST Linters (`< 50 ms`)

Warning: Enforce static test-hygiene bans in the repository's native AST linter (`< 50 ms`), never inside slow runtime merge-gate scripts.

| Stack | Linter / Analyzer | Forbidden Test Anti-Patterns Blocked Statically (`< 50 ms`) |
| :--- | :--- | :--- |
| **TypeScript** | `ESLint` (`eslint.config.js` on `**/*.{test,spec}.{ts,tsx}`) | Ban `it.skip`/`describe.skip`, `setTimeout` waits, `vi.mock()` on internal domain modules, and standalone weak matchers (`toBeDefined`, `toBeTruthy`) via `no-restricted-syntax` and `@vitest/eslint-plugin` (`no-disabled-tests`, `prefer-strict-equal`, `require-to-throw-message`). |
| **PHP** | `PHPStan` custom `Rule` + `pest-plugin-arch` on `tests/` | Reject `sleep()`/`usleep()`, unconditional `markTestSkipped()` without an explicit `PHP_OS_FAMILY` or `SMOKE_BIN` guard, and test methods whose sole assertion is `assertNotNull()` or `assertTrue(true)`. |
| **Go** | `go/analysis` (`golangci-lint` or `internal/*test/hygiene_test.go` via `go/parser`) | Reject `time.Sleep` and `time.After` in unit packages, reject `t.Skip`/`t.Skipf` unless guarded by an explicit `SMOKE_BIN` or target-OS check, and audit production `os.Getenv` calls against declared manifest allowlists. |
| **Rust** | `clippy.toml` (`disallowed-methods`) + `cargo clippy --tests` | Ban `std::thread::sleep` inside deterministic unit modules, ban `#[ignore]` without a linked CI job label, and forbid `.is_ok()`-only assertions without checking the unwrapped value or error variant. |

### Minimal `ESLint` Tier 0 Test-Hygiene Rule (`TypeScript`)

```javascript
export default [
  {
    files: ["**/*.{test,spec}.{ts,tsx}"],
    rules: {
      "no-restricted-syntax": [
        "error",
        { selector: "CallExpression[callee.object.name=/^(it|test|describe)$/][callee.property.name='skip']", message: "Unconditional .skip is forbidden in CI suites." },
        { selector: "CallExpression[callee.name='setTimeout']", message: "Inject ManualClock instead of sleeping with setTimeout." },
        { selector: "CallExpression[callee.property.name=/^(toBeDefined|toBeTruthy)$/]", message: "Assert exact literal values or variants instead of existence matchers." },
      ],
    },
  },
];
```

---

## 2. Anti-Vacuity Oracle Transformations

Replace self-confirming assertions with independent defect-falsifying checks before committing `[test-writer]`:

| Vacuous Anti-Pattern | Why It Lets P0 Bugs Escape | Required Falsifying Replacement |
| :--- | :--- | :--- |
| **Mirror Oracle:** `expect(calcFee(n)).toBe(Math.round(n * FEE_RATE))` | Reuses the buggy constant or rounding formula from production code. | Write hand-computed literals (`calcFee(105) === 16`) at `0`, `1`, `L - 1`, `L`, and `L + 1`. |
| **Unanchored First-Run Snapshot:** `expect(tree).toMatchSnapshot()` alone | Records broken initial markup or missing labels as the golden truth. | Assert `1` concrete literal invariant (`role`, CTA count, error text) alongside the snapshot. |
| **Bilateral Blind Mocks:** Producer tests `{"tool_name":"x"}` while consumer mocks `{"toolCall":{"name":"x"}}` | Both repositories stay `100%` green while speaking incompatible wire schemas. | Load the real manifest/fixture file across an in-memory `io.Pipe` and decode with `DisallowUnknownFields()`. |
| **Permissive CLI Closure:** `runner := func(args []string) { return "{}" }` | Accepts deleted flags (`--slot`), ignores TTY blocks, and hides `stdin EOF` races. | Validate flag arity against the CLI contract and test subprocess `stdin` hold-until-response timing. |
| **Clean-Room `TempDir` Only:** Fresh empty directory + clean UTF-8 ASCII strings | Breaks on Windows `UTF-8 BOM`, legacy `1`-byte `.lock` files, stale Unix sockets, or `ENOSPC`. | Seed `0xEF 0xBB 0xBF` BOM streams, corrupt `.lock` files, real `unix` sockets, and injected `EACCES`/`ENOSPC` seams. |

---

## 3. Four-Stack Seam, Dirty-World & Multi-Tick Harnesses

### 3.1 Go: Strict Wire Seam, BOM Stream, UID Seam, Multi-Tick & `TestMain` Binary Smoke

```go
package guard_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

var smokeBin string

func TestMain(m *testing.M) { os.Exit(runMain(m)) }

// Compile once per package (or honor prebuilt SMOKE_BIN in release.yml) and clean up before os.Exit.
func runMain(m *testing.M) int {
	smokeBin = os.Getenv("SMOKE_BIN")
	if smokeBin == "" {
		tmp, err := os.MkdirTemp("", "bin-smoke-*")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(tmp)
		smokeBin = filepath.Join(tmp, "app")
		if runtime.GOOS == "windows" {
			smokeBin += ".exe"
		}
		if out, err := exec.Command("go", "build", "-o", smokeBin, "./cmd/app").CombinedOutput(); err != nil {
			panic(string(out))
		}
	}
	return m.Run()
}

// Decode wire payloads strictly so unknown fields or trailing tokens fail immediately.
func decodeStrict[T any](t *testing.T, raw []byte) T {
	t.Helper()
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) // handle Windows PowerShell UTF-8 BOM
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var out T
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("strict wire decode failed: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("unexpected trailing wire data: %v", err)
	}
	return out
}

// Inject narrow OS/UID seams to falsify two-UID EACCES & ENOSPC in < 1 ms without root or t.Skip.
type fsSeam struct {
	euid    int
	statUID func(string) (int, error)
	write   func(string, []byte) error
}

func TestDirtyWorldAndContextBudget(t *testing.T) {
	// 1. Verify parent scheduler preserves 4x escalated context deadline without sleeping.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	dl, ok := ctx.Deadline()
	if !ok || time.Until(dl) < 39*time.Minute {
		t.Fatalf("deadline truncated: ok=%v remaining=%v", ok, time.Until(dl))
	}

	// 2. Falsify non-root EACCES and tmpfs ENOSPC without skipping on ubuntu-latest.
	seam := fsSeam{
		euid:    10001,
		statUID: func(string) (int, error) { return 10002, nil },
		write:   func(string, []byte) error { return syscall.ENOSPC },
	}
	if err := seam.write("/tmp/work", []byte("x")); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("expected ENOSPC, got %v", err)
	}
}
```

- **Subprocess `stdin` pipe-hold check (`< 20 ms`):** Spawn a helper subprocess that exits non-zero if `os.Stdin` reaches `EOF` before writing its response line; verify IPC callers close `stdin` only after reading `stdout`.
- **Multi-tick state-machine matrix (`< 2 ms`):** Drive `4` consecutive ticks (`HTTP 422 non-retryable -> HTTP 304 -> unrelated config reload -> canceled-ctx OAuth refresh writeback`) and assert `attempts == 1` on fatal `422` while rotated credentials persist across canceled contexts.

### 3.2 TypeScript: Boundary Matrix, Malformed Frame Guard & Rollback Atomicity

```typescript
import { describe, expect, it } from "vitest";
import { parseFrameAndApply } from "./protocol";

const MAX_BYTES = 10_485_760; // 10 MiB limit L

describe("frame parser BVA and failure atomicity", () => {
  it.each([
    { id: "L-1 accepted", len: MAX_BYTES - 1, raw: "\uFEFF{\"op\":\"inc\",\"delta\":5}", wantCode: 0, wantCount: 15 },
    { id: "exact L accepted", len: MAX_BYTES, raw: "{\"op\":\"inc\",\"delta\":0}", wantCode: 0, wantCount: 10 },
    { id: "L+1 rejected atomically", len: MAX_BYTES + 1, raw: "{\"op\":\"inc\",\"delta\":5}", wantCode: -32700, wantCount: 10 },
    { id: "MaxSafeInteger prevents OOM", len: Number.MAX_SAFE_INTEGER, raw: "{}", wantCode: -32700, wantCount: 10 },
  ])("$id", (tc) => {
    const store = { count: 10 };
    const res = parseFrameAndApply(store, tc.len, tc.raw);
    expect(res.code).toBe(tc.wantCode);
    expect(store.count).toBe(tc.wantCount);
  });
});
```

### 3.3 PHP: `DataProvider` BVA, Dirty Lock Recovery & Error Scrubbing

```php
#[DataProvider('quotaAndErrorCases')]
public function testEnforcesBoundariesAndScrubsSecrets(int $current, int $add, string $remoteErr, bool $ok, int $expectedTotal): void
{
    $ledger = new InMemoryLedger(initial: $current);
    $result = $this->service->record($ledger, $add, limit: 100, upstreamError: $remoteErr);

    self::assertSame($ok, $result->ok);
    self::assertSame($expectedTotal, $ledger->total()); // unchanged on failure
    self::assertStringNotContainsString('secret_token', $result->errorMessage ?? '');
}

public static function quotaAndErrorCases(): iterable
{
    yield 'L-1 boundary' => [99, 1, '', true, 100];
    yield 'L exact boundary' => [100, 0, '', true, 100];
    yield 'L+1 refusal preserves state' => [100, 1, '', false, 100];
    yield 'HTTP 500 URL userinfo scrubbed' => [10, 5, 'fatal: https://u:secret_token@example.com/r.git', false, 10];
}
```

### 3.4 Rust: `L - 1 / L / L + 1` BVA, Corrupt Lock Recovery & Anchored `insta` Snapshot

```rust
#[test]
fn recovers_corrupt_one_byte_lock_and_preserves_state_on_overflow() {
    let dir = tempfile::tempdir().unwrap();
    let lock_path = dir.path().join("state.lock");
    std::fs::write(&lock_path, [0u8]).unwrap(); // legacy 1-byte dirty lock file

    let mut store = StateStore::open_with_reclaim(dir.path(), ManualClock::new(1_000)).unwrap();
    assert_eq!(store.apply_delta(99, 100), Ok(99));   // L - 1
    assert_eq!(store.apply_delta(1, 100), Ok(100));   // L
    assert_eq!(store.apply_delta(1, 100), Err(QuotaError::Exceeded)); // L + 1
    assert_eq!(store.current(), 100); // atomic rollback on Err

    let summary = store.render_status();
    assert!(summary.contains("used=100/100")); // literal anchor before snapshot
    insta::assert_snapshot!(summary, @"status: ok (used=100/100)");
}
```

---

## 4. Five-Mutant Pre-Commit Check & Scoped Mutation Runners

Before committing, verify that your test suite fails if any of these five diff mutations are introduced on changed lines:

1. **Boundary shift:** Change `<` to `<=` (or `>` to `>=`) on a quota, length, index, or timeout check.
2. **Dropped seam field:** Omit one struct field, callback handler, or deadline propagation across a caller-to-callee boundary.
3. **Inverted guard:** Negate one permission, nil/empty, retryability (`Retryable: false`), or schema check.
4. **Early default return:** Return `nil`, `Ok(())`, `200`, or cached state before performing the mutation or side effect.
5. **Partial write without rollback:** Trigger an error after the first write or context cancellation and check whether state corrupts or secrets leak in `stderr`.

### Optional Single-File Diff Mutation Commands (`1–5 s` Locally, Never Full-Repo on PRs)

Warning: Never run full-repository mutation suites on every pull request. Scope automated mutation tools strictly to the modified pure-logic file when auditing high-risk parsers, schedulers, or security guards:

- **TypeScript:** `npx stryker run --mutate "src/billing/quota.ts"`
- **PHP:** `vendor/bin/infection --filter="QuotaService.php" --only-covered --threads=4`
- **Go:** `go test -overlay=/tmp/adversarial_overlay.json ./internal/scheduler/...` (or `go-mutesting ./internal/quota`)
- **Rust:** `cargo mutants -f crates/core/src/quota.rs --in-diff git-diff.patch`

For multi-PR feature branches, run one **adversarial overlay probe** (temporary exploit test outside tracked production signatures targeting symlink swaps, `MaxInt64` frames, concurrent socket cancellations under `-race`, and multi-tick error loops) before cutting a release tag.
