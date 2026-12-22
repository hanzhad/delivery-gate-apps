# diff-budget

Enforces line and byte size limits across production, test, and generated-file diff buckets.

## Why It Helps

Prevents oversized pull requests that are hard to review and encourages smaller, safer vertical slices.

## Default Limits

- `max_prod_lines`: `600` added lines.
- `max_prod_bytes`: `49152` added UTF-8 bytes.
- `max_test_lines`: `1500` added lines.
- `max_test_bytes`: `122880` added UTF-8 bytes.
- `max_zero_bucket_bytes`: `2097152` added UTF-8 bytes (docs, lockfiles, fixtures, generated assets).

## Extra Options

- `test_globs`: extra file patterns counted as tests.
- `generated_globs` / `fixture_globs`: extra file patterns counted in the zero bucket.
- `skip_on_rollup`: skip size checks on verified rollup pull requests (default `true`).

## Install

```sh
delivery-gate app install diff-budget
```
