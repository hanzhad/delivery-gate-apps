# breaker-auto-park

Parks the active workspace automatically when a merge gate trips the circuit breaker.

## Why It Helps

Freezes work in place after repeated review rejections so you can inspect the state before making more changes.

## Behavior

- Runs after gate evaluation.
- Skips parking in read-only mode or when no workspace is active.
- Logs a warning without altering the circuit breaker verdict if parking fails.

## Install

```sh
delivery-gate app install breaker-auto-park
```
