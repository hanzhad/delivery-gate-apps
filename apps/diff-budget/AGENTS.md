# diff-budget Rules

`diff-budget` enforces vertical-slice line and byte limits across `zero`, `test`, and `prod` buckets.

## Requirements

- Keep production changes within `max_prod_lines` (default `600`) and `max_prod_bytes` (default `49152`).
- Keep test changes within `max_test_lines` (default `1500`) and `max_test_bytes` (default `122880`).
- Keep lockfiles, docs, fixtures, and generated assets within `max_zero_bucket_bytes` (default `2097152`).
- Run `delivery-gate diff-check` locally before opening or updating a pull request.
- Scope each pull request to one domain; `diff-budget` enforces line and byte volume limits, not domain cohesion.
- Split oversized work into sequential slices instead of requesting budget overrides.
